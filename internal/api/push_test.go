package api

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/mailparse"
	"github.com/abnormisdictum/maildaemon/internal/oidc"
	"github.com/abnormisdictum/maildaemon/internal/oidc/oidctest"
	"github.com/abnormisdictum/maildaemon/internal/push"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// fakeGateway is a UnifiedPush gateway such as ntfy: it accepts messages
// for known topics and answers 404 for others.
type fakeGateway struct {
	*httptest.Server
	mu   sync.Mutex
	got  chan *http.Request
	body map[*http.Request][]byte
	gone map[string]bool
	// As an ntfy server: its API answers, the accepted token and the
	// reservations made (topic -> everyone's permission).
	ntfy     bool
	token    string
	reserved map[string]string
	rule     string // a topic prefix covered by an administrator's access rule
}

func newGateway(t *testing.T) *fakeGateway {
	g := &fakeGateway{got: make(chan *http.Request, 20), body: map[*http.Request][]byte{}, gone: map[string]bool{}, reserved: map[string]string{}}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			g.mu.Lock()
			defer g.mu.Unlock()
			switch {
			case !g.ntfy:
				http.NotFound(w, r)
			case r.URL.Path == "/v1/health":
				w.Write([]byte(`{"healthy":true}`))
			case r.Header.Get("Authorization") != "Bearer "+g.token:
				w.WriteHeader(401)
				w.Write([]byte(`{"code":40101,"http":401,"error":"unauthorized"}`))
			case r.Method == "POST" && r.URL.Path == "/v1/account/reservation":
				var req struct{ Topic, Everyone string }
				json.NewDecoder(r.Body).Decode(&req)
				if g.rule != "" && strings.HasPrefix(req.Topic, g.rule) {
					w.WriteHeader(http.StatusConflict)
					w.Write([]byte(`{"code":40902,"http":409,"error":"conflict: access control entry for topic or topic pattern already exists"}`))
					return
				}
				g.reserved[req.Topic] = req.Everyone
				w.Write([]byte(`{"success":true}`))
			case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/v1/account/reservation/"):
				delete(g.reserved, strings.TrimPrefix(r.URL.Path, "/v1/account/reservation/"))
				w.Write([]byte(`{"success":true}`))
			default:
				http.NotFound(w, r)
			}
			return
		}
		b, _ := io.ReadAll(r.Body)
		g.mu.Lock()
		gone := g.gone[r.URL.Path]
		g.body[r] = b
		g.mu.Unlock()
		if gone {
			http.NotFound(w, r)
			return
		}
		g.got <- r
	}))
	t.Cleanup(g.Close)
	return g
}

// phone is an app installation with its Web Push keys.
type phone struct {
	key  *ecdh.PrivateKey
	auth []byte
}

func newPhone() phone {
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	a := make([]byte, 16)
	rand.Read(a)
	return phone{k, a}
}

func (p phone) register(endpoint string) map[string]any {
	return map[string]any{"name": "Pixel", "endpoint": endpoint, "p256dh": base64.RawURLEncoding.EncodeToString(p.key.PublicKey().Bytes()),
		"auth": base64.RawURLEncoding.EncodeToString(p.auth)}
}

// receive waits for the next message at the gateway and decrypts it.
func (g *fakeGateway) receive(t *testing.T, p phone) (*http.Request, push.Payload) {
	t.Helper()
	select {
	case r := <-g.got:
		g.mu.Lock()
		body := g.body[r]
		g.mu.Unlock()
		plain, err := push.Decrypt(p.key, p.auth, body)
		if err != nil {
			t.Fatalf("cannot decrypt the push message: %v", err)
		}
		var pl push.Payload
		if err := json.Unmarshal(plain, &pl); err != nil {
			t.Fatal(err)
		}
		return r, pl
	case <-time.After(10 * time.Second):
		t.Fatal("no push message arrived")
	}
	return nil, push.Payload{}
}

func (g *fakeGateway) quiet(t *testing.T) {
	t.Helper()
	select {
	case r := <-g.got:
		t.Fatalf("unexpected push to %s", r.URL)
	case <-time.After(500 * time.Millisecond):
	}
}

func TestPushNotifications(t *testing.T) {
	o := setupOrgMail(t)
	lastServer.push.AllowLoopback = true
	gw := newGateway(t)
	me := o.user
	ph := newPhone()

	var status struct {
		Available bool
		Reason    string
		Gateways  []string
		VAPID     string `json:"vapid_public_key"`
		Devices   []store.PushDevice
	}
	me.expect(200, "GET", "/me/push", nil, &status)
	if status.Available || status.Reason == "" || status.VAPID == "" {
		t.Fatalf("before the organization allows it: %+v", status)
	}
	me.expect(400, "POST", "/me/push/devices", ph.register(gw.URL+"/upTopic1?up=1"), nil)

	// The organization turns notifications on with its gateway.
	me.expect(400, "PUT", "/admin/settings", map[string]any{"push.gateways": "ftp://ntfy.example.com"}, nil)
	me.expect(200, "PUT", "/admin/settings", map[string]any{"push.enabled": true, "push.gateways": gw.URL + ", https://ntfy.sh"}, nil)
	me.expect(200, "GET", "/me/push", nil, &status)
	if !status.Available || len(status.Gateways) != 2 {
		t.Fatalf("after: %+v", status)
	}

	// Only endpoints under an allowed gateway, with valid keys.
	me.expect(400, "POST", "/me/push/devices", ph.register("https://evil.example/upX"), nil)
	bad := ph.register(gw.URL + "/upTopic1?up=1")
	bad["p256dh"] = "bm90IGEga2V5"
	me.expect(400, "POST", "/me/push/devices", bad, nil)
	var dev store.PushDevice
	me.expect(201, "POST", "/me/push/devices", ph.register(gw.URL+"/upTopic1?up=1"), &dev)
	var again store.PushDevice
	me.expect(201, "POST", "/me/push/devices", ph.register(gw.URL+"/upTopic1?up=1"), &again)
	if again.ID != dev.ID {
		t.Fatal("registering the same endpoint twice made two devices")
	}

	// A test message: encrypted for the phone, signed with VAPID.
	me.expect(200, "POST", "/me/push/devices/"+dev.ID+"/test", nil, nil)
	r, pl := gw.receive(t, ph)
	if pl.Type != "test" || r.Header.Get("Content-Encoding") != "aes128gcm" || !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") ||
		!strings.Contains(r.Header.Get("Authorization"), "k="+status.VAPID) {
		t.Fatalf("test message: %+v %v", pl, r.Header)
	}

	// New mail in the inbox notifies; old mail, read mail and mail outside
	// the inbox do not.
	store1 := func(box store.Mailbox, subject, extra string, date time.Time) string {
		var id string
		raw := "From: Anna <anna@x.example>\r\nTo: pat@x.test\r\nSubject: " + subject + "\r\n" + extra + "\r\nHello\r\n"
		err := o.st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) (err error) {
			id, err = tx.StoreMessage(store.NewMessage{TenantID: o.tn.ID, UserID: o.me.ID, AccountID: box.AccountID,
				MailboxID: box.ID, InternalDate: &date}, mailparse.Parse([]byte(raw)))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	now := time.Now()
	fresh := store1(o.inbox, "Lunch?", "X-Priority: 1\r\n", now)
	old := store1(o.inbox, "Ancient", "", now.Add(-72*time.Hour))
	elsewhere := store1(o.archive, "Filed", "", now)
	lastServer.push.NewMail(o.tn.ID, o.me.ID, []string{fresh, old, elsewhere})
	_, pl = gw.receive(t, ph)
	if pl.Type != "mail" || pl.Count != 1 || pl.Messages[0].ID != fresh || pl.Messages[0].Subject != "Lunch?" ||
		pl.Messages[0].From != "Anna" || !pl.Messages[0].Important {
		t.Fatalf("new mail payload: %+v", pl)
	}
	lastServer.push.NewMail(o.tn.ID, o.me.ID, []string{old, elsewhere})
	gw.quiet(t)

	// Only important mail, for phones that asked so.
	reg := ph.register(gw.URL + "/upTopic1?up=1")
	reg["only_important"] = true
	me.expect(200, "PUT", "/me/push/devices/"+dev.ID, reg, nil)
	plain := store1(o.inbox, "Plain", "", now)
	lastServer.push.NewMail(o.tn.ID, o.me.ID, []string{plain})
	gw.quiet(t)

	// Another user cannot see, test, change or remove the phone.
	me.expect(201, "POST", "/admin/users", map[string]string{"email": "eve@org.test", "name": "Eve", "role": "user", "password": "temporary password"}, nil)
	eve := newClient(t, me.srv)
	eve.expect(200, "POST", "/auth/login", map[string]string{"email": "eve@org.test", "password": "temporary password"}, nil)
	eve.expect(200, "POST", "/me/password", map[string]string{"current_password": "temporary password", "new_password": "eve's own password"}, nil)
	eve.expect(200, "GET", "/me/push", nil, &status)
	if len(status.Devices) != 0 {
		t.Fatal("another user's phones are listed")
	}
	eve.expect(404, "POST", "/me/push/devices/"+dev.ID+"/test", nil, nil)
	eve.expect(404, "PUT", "/me/push/devices/"+dev.ID, newPhone().register(gw.URL+"/upEve"), nil)
	eve.expect(404, "DELETE", "/me/push/devices/"+dev.ID, nil, nil)

	// A phone the gateway no longer knows is removed.
	gw.mu.Lock()
	gw.gone["/upTopic1"] = true
	gw.mu.Unlock()
	me.expect(502, "POST", "/me/push/devices/"+dev.ID+"/test", nil, nil)
	me.expect(200, "GET", "/me/push", nil, &status)
	if len(status.Devices) != 0 {
		t.Fatal("a phone the gateway forgot was kept")
	}

	// Turning notifications off stops them.
	me.expect(201, "POST", "/me/push/devices", ph.register(gw.URL+"/upTopic2?up=1"), &dev)
	me.expect(200, "PUT", "/admin/settings", map[string]any{"push.enabled": false}, nil)
	lastServer.push.NewMail(o.tn.ID, o.me.ID, []string{store1(o.inbox, "After", "X-Priority: 1\r\n", now)})
	gw.quiet(t)
}

// TestAppSingleSignOn: the phone app signs in through a browser tab and
// collects its session with a one-time code and its own secret.
func TestAppSingleSignOn(t *testing.T) {
	_, admin, _, _, newC := setupOrg(t)
	lastServer.oidcAllowLoopback = true
	idp := oidctest.New()
	defer idp.Close()
	yes := true
	idp.User = oidctest.User{Subject: "sub-a", Email: "a@org.test", EmailVerified: &yes}
	admin.expect(200, "PUT", "/admin/settings", map[string]any{"oidc.enabled": true, "oidc.issuer": idp.URL,
		"oidc.client_id": idp.ClientID, "oidc.client_secret": idp.Secret, "oidc.domains": "org.test"}, nil)

	signIn := func(app *client, challenge string) (code, errCode string) {
		var start struct {
			RedirectURL string `json:"redirect_url"`
		}
		app.expect(200, "POST", "/auth/oidc/start", map[string]string{"email": "a@org.test", "app_challenge": challenge}, &start)
		callback := idpRedirect(t, start.RedirectURL)
		// The browser tab: no cookies of the app.
		noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := noFollow.Get(callback)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		loc, _ := url.Parse(resp.Header.Get("Location"))
		if resp.StatusCode != http.StatusFound || loc.Scheme != "maildaemon" {
			t.Fatalf("callback did not return to the app: %d %s", resp.StatusCode, loc)
		}
		return loc.Query().Get("code"), loc.Query().Get("error")
	}
	verifier := oidc.Random(32)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	app := newC()
	code, errCode := signIn(app, challenge)
	if code == "" || errCode != "" {
		t.Fatalf("no code: %q", errCode)
	}
	// Someone who caught the redirect has the code but not the secret.
	thief := newC()
	thief.expect(400, "POST", "/auth/oidc/app", map[string]string{"code": code, "verifier": oidc.Random(32)}, nil)
	// The code was used up by the failed attempt: start again.
	code, _ = signIn(app, challenge)
	app.expect(200, "POST", "/auth/oidc/app", map[string]string{"code": code, "verifier": verifier}, nil)
	var me struct{ User store.User }
	app.expect(200, "GET", "/me", nil, &me)
	if me.User.Email != "a@org.test" {
		t.Fatal("the app is not signed in")
	}
	app.expect(400, "POST", "/auth/oidc/app", map[string]string{"code": code, "verifier": verifier}, nil) // once only

	// A refusal reaches the app as an error code.
	idp.User = oidctest.User{Subject: "sub-b", Email: "a@org.test", EmailVerified: &yes}
	if _, errCode := signIn(newC(), challenge); errCode != "no_account" {
		t.Fatalf("error to the app: %q", errCode)
	}
}

func TestPushTopics(t *testing.T) {
	o := setupOrgMail(t)
	lastServer.push.AllowLoopback = true
	o.platform.expect(200, "PUT", "/platform/settings", map[string]any{"push.allow_private": true}, nil)
	gw := newGateway(t)
	me := o.user
	me.expect(200, "PUT", "/admin/settings", map[string]any{"push.enabled": true, "push.gateways": gw.URL}, nil)
	ph := newPhone()
	var st struct{ Topics string }
	me.expect(200, "GET", "/me/push", nil, &st)
	if st.Topics != "manual" {
		t.Fatalf("topics without a token: %q", st.Topics)
	}

	// Not an ntfy server: MailDaemon says it cannot create topics.
	var d store.PushDevice
	me.expect(201, "POST", "/me/push/devices", ph.register(gw.URL+"/upPlain1?up=1"), &d)
	if d.TopicStatus != push.TopicUnsupported || !strings.Contains(d.TopicNote, "not an ntfy server") {
		t.Fatalf("plain gateway: %+v", d)
	}

	// ntfy without a token: the topic is left to the gateway's rules.
	gw.mu.Lock()
	gw.ntfy, gw.token = true, "tk_secret"
	gw.mu.Unlock()
	me.expect(200, "PUT", "/me/push/devices/"+d.ID, ph.register(gw.URL+"/upOpen22?up=1"), &d)
	if d.TopicStatus != push.TopicOpen || !strings.Contains(d.TopicNote, "*:up*:write-only") {
		t.Fatalf("no token: %+v", d)
	}

	// A wrong token is reported.
	me.expect(200, "PUT", "/admin/settings", map[string]any{"push.ntfy_token": "tk_wrong"}, nil)
	me.expect(200, "PUT", "/me/push/devices/"+d.ID, ph.register(gw.URL+"/upWrong3?up=1"), &d)
	if d.TopicStatus != push.TopicFailed || !strings.Contains(d.TopicNote, "refused") {
		t.Fatalf("wrong token: %+v", d)
	}

	// With the token, the topic is reserved: readable by everyone (the
	// phone), writable by MailDaemon, which publishes with the token while
	// still signing with VAPID.
	me.expect(200, "PUT", "/admin/settings", map[string]any{"push.ntfy_token": "tk_secret"}, nil)
	me.expect(200, "GET", "/me/push", nil, &st)
	if st.Topics != "automatic" {
		t.Fatalf("topics with a token: %q", st.Topics)
	}
	me.expect(200, "PUT", "/me/push/devices/"+d.ID, ph.register(gw.URL+"/upTopic44?up=1"), &d)
	gw.mu.Lock()
	everyone := gw.reserved["upTopic44"]
	gw.mu.Unlock()
	if d.TopicStatus != push.TopicReserved || everyone != "read-only" {
		t.Fatalf("reserved: %+v (everyone %q)", d, everyone)
	}
	me.expect(200, "POST", "/me/push/devices/"+d.ID+"/test", nil, nil)
	r, pl := gw.receive(t, ph)
	auth, _ := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("auth"))
	if pl.Type != "test" || string(auth) != "Bearer tk_secret" || !strings.HasPrefix(r.Header.Get("Authorization"), "vapid ") || r.URL.Query().Get("up") != "1" {
		t.Fatalf("publish: auth %q, header %q, query %q", auth, r.Header.Get("Authorization"), r.URL.RawQuery)
	}

	// A new endpoint for the phone releases the old topic; removing the phone releases its topic.
	me.expect(200, "PUT", "/me/push/devices/"+d.ID, ph.register(gw.URL+"/upTopic55?up=1"), &d)
	gw.mu.Lock()
	_, old := gw.reserved["upTopic44"]
	_, cur := gw.reserved["upTopic55"]
	gw.mu.Unlock()
	if old || !cur {
		t.Fatalf("new endpoint: reservations %v", gw.reserved)
	}

	// The gateway's own UnifiedPush rule covers every up* topic, so ntfy
	// refuses the reservation: MailDaemon says so, keeps sending with its
	// token, and does not ask the phone to register again.
	gw.mu.Lock()
	gw.rule = "up"
	gw.mu.Unlock()
	me.expect(200, "PUT", "/me/push/devices/"+d.ID, ph.register(gw.URL+"/upRuled66?up=1"), &d)
	if d.TopicStatus != push.TopicShared || !strings.Contains(d.TopicNote, "already covers") || strings.Contains(d.TopicNote, "Register") {
		t.Fatalf("server rule: %+v", d)
	}
	me.expect(200, "POST", "/me/push/devices/"+d.ID+"/test", nil, nil)
	r, _ = gw.receive(t, ph)
	if auth, _ := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("auth")); string(auth) != "Bearer tk_secret" {
		t.Fatalf("publish under a server rule: auth %q", auth)
	}

	me.expect(204, "DELETE", "/me/push/devices/"+d.ID, nil, nil)
	gw.mu.Lock()
	n := len(gw.reserved)
	gw.mu.Unlock()
	if n != 0 {
		t.Fatalf("removed phone: reservations %v", gw.reserved)
	}
}
