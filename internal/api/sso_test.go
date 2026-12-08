package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/abnormisdictum/maildaemon/internal/oidc/oidctest"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// ssoSignIn runs a whole single sign-on in client c and returns the error
// code the sign-in page would show ("" for success).
func ssoSignIn(t *testing.T, c *client, email string) string {
	t.Helper()
	var start struct {
		RedirectURL string `json:"redirect_url"`
		Detail      string
	}
	if got := c.do("POST", "/auth/oidc/start", map[string]string{"email": email}, &start); got != 200 {
		return "start:" + start.Detail
	}
	callback := idpRedirect(t, start.RedirectURL)
	return finishSSO(t, c, callback)
}

// idpRedirect lets the fake provider sign in and returns where it sends
// the browser back to.
func idpRedirect(t *testing.T, authURL string) string {
	t.Helper()
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noFollow.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("provider answered %d", resp.StatusCode)
	}
	return resp.Header.Get("Location")
}

// finishSSO opens the callback in c and returns the error code.
func finishSSO(t *testing.T, c *client, callback string) string {
	t.Helper()
	resp, err := c.hc.Get(callback)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	page := string(body)
	switch {
	case strings.Contains(page, `url=/"`):
		return ""
	case strings.Contains(page, "sso_error="):
		i := strings.Index(page, "sso_error=") + len("sso_error=")
		return page[i : i+strings.IndexByte(page[i:], '"')]
	}
	t.Fatalf("unexpected callback page: %s", page)
	return ""
}

func TestSingleSignOn(t *testing.T) {
	platform, admin, tn, st, newC := setupOrg(t)
	lastServer.oidcAllowLoopback = true
	idp := oidctest.New()
	defer idp.Close()
	yes, no := true, false

	var boot struct{ SSO bool }
	newC().expect(200, "GET", "/bootstrap", nil, &boot)
	if boot.SSO {
		t.Fatal("single sign-on offered before any organization set it up")
	}
	admin.expect(200, "PUT", "/admin/settings", map[string]any{"oidc.enabled": true, "oidc.issuer": idp.URL,
		"oidc.client_id": idp.ClientID, "oidc.client_secret": idp.Secret, "oidc.domains": "Org.test, @org2.test"}, nil)
	var info struct {
		RedirectURL string `json:"redirect_url"`
	}
	admin.expect(200, "GET", "/admin/oidc", nil, &info)
	if !strings.HasSuffix(info.RedirectURL, "/api/v1/auth/oidc/callback") {
		t.Fatalf("redirect URL: %q", info.RedirectURL)
	}
	var test struct {
		OK     bool
		Detail string
	}
	admin.expect(200, "POST", "/admin/oidc/test", map[string]string{"issuer": idp.URL}, &test)
	if !test.OK {
		t.Fatalf("provider test: %s", test.Detail)
	}
	newC().expect(200, "GET", "/bootstrap", nil, &boot)
	if !boot.SSO {
		t.Fatal("single sign-on not offered")
	}

	// An existing user, by a verified address: signed in and linked.
	idp.User = oidctest.User{Subject: "sub-admin", Email: "A@org.test", EmailVerified: &yes}
	c := newC()
	if code := ssoSignIn(t, c, "a@org.test"); code != "" {
		t.Fatalf("existing user: %s", code)
	}
	var me struct{ User store.User }
	c.expect(200, "GET", "/me", nil, &me)
	if me.User.Email != "a@org.test" {
		t.Fatalf("signed in as %s", me.User.Email)
	}
	var sessions []store.Session
	c.expect(200, "GET", "/me/sessions", nil, &sessions)
	if !sessions[0].SSO {
		t.Fatal("the session is not marked as single sign-on")
	}
	// Linked by subject: the email the provider sends no longer matters.
	idp.User = oidctest.User{Subject: "sub-admin", Email: "renamed@elsewhere.example"}
	if code := ssoSignIn(t, newC(), "a@org.test"); code != "" {
		t.Fatalf("linked user: %s", code)
	}
	// Another provider account with the same address cannot take it over.
	idp.User = oidctest.User{Subject: "sub-intruder", Email: "a@org.test", EmailVerified: &yes}
	if code := ssoSignIn(t, newC(), "a@org.test"); code != "no_account" {
		t.Fatalf("second account for a linked user: %q", code)
	}

	// New users: only when allowed, and only in the organization's domains.
	idp.User = oidctest.User{Subject: "sub-new", Email: "new@org.test", Name: "New Person", EmailVerified: &yes}
	if code := ssoSignIn(t, newC(), "new@org.test"); code != "no_account" {
		t.Fatalf("new user without automatic accounts: %q", code)
	}
	admin.expect(200, "PUT", "/admin/settings", map[string]any{"oidc.auto_create": true}, nil)
	c = newC()
	if code := ssoSignIn(t, c, "new@org.test"); code != "" {
		t.Fatalf("new user: %s", code)
	}
	c.expect(200, "GET", "/me", nil, &me)
	if me.User.Role != store.RoleUser || me.User.Name != "New Person" || me.User.TenantID != tn.ID {
		t.Fatalf("created user: %+v", me.User)
	}
	idp.User = oidctest.User{Subject: "sub-x", Email: "x@org.test", EmailVerified: &no}
	if code := ssoSignIn(t, newC(), "x@org.test"); code != "unverified" {
		t.Fatalf("unverified address: %q", code)
	}
	idp.User = oidctest.User{Subject: "sub-y", Email: "y@outside.example"} // the provider says nothing about verification
	if code := ssoSignIn(t, newC(), "y@org.test"); code != "unverified" {
		t.Fatalf("an address outside the domains: %q", code)
	}
	if code := ssoSignIn(t, newC(), "nobody@unknown.example"); !strings.HasPrefix(code, "start:") {
		t.Fatalf("an address of no organization: %q", code)
	}

	// The callback works once, and only in the browser that started it.
	idp.User = oidctest.User{Subject: "sub-admin"}
	c = newC()
	var start struct {
		RedirectURL string `json:"redirect_url"`
	}
	c.expect(200, "POST", "/auth/oidc/start", map[string]string{"email": "a@org.test"}, &start)
	callback := idpRedirect(t, start.RedirectURL)
	if code := finishSSO(t, newC(), callback); code != "expired" {
		t.Fatalf("callback in another browser: %q", code)
	}
	c.expect(200, "POST", "/auth/oidc/start", map[string]string{"email": "a@org.test"}, &start)
	callback = idpRedirect(t, start.RedirectURL)
	if code := finishSSO(t, c, callback); code != "" {
		t.Fatalf("callback: %q", code)
	}
	if code := finishSSO(t, c, callback); code != "expired" {
		t.Fatalf("replayed callback: %q", code)
	}
	// A refusal at the provider.
	u, _ := url.Parse(callback)
	q := u.Query()
	q.Set("error", "access_denied")
	c.expect(200, "POST", "/auth/oidc/start", map[string]string{"email": "a@org.test"}, &start)
	state, _ := url.Parse(start.RedirectURL)
	q.Set("state", state.Query().Get("state"))
	u.RawQuery = q.Encode()
	if code := finishSSO(t, c, u.String()); code != "denied" {
		t.Fatalf("access denied: %q", code)
	}

	// Two-factor sign-in after single sign-on is the provider's job: a
	// session from the provider is not stopped by the requirement, a
	// password session without a second factor is.
	admin.expect(200, "PUT", "/admin/settings", map[string]any{"auth.require_mfa": true}, nil)
	admin.expectCode(403, "mfa_setup_required", "GET", "/mail/accounts", nil)
	c = newC()
	idp.User = oidctest.User{Subject: "sub-admin"}
	if code := ssoSignIn(t, c, "a@org.test"); code != "" {
		t.Fatalf("sign-in with two-factor required: %s", code)
	}
	c.expect(200, "GET", "/mail/accounts", nil, nil)
	c.expect(200, "PUT", "/admin/settings", map[string]any{"auth.require_mfa": false}, nil)

	// Required single sign-on: members lose password sign-in, admins keep it.
	admin.expect(201, "POST", "/admin/users", map[string]string{"email": "m@org.test", "name": "M", "role": "user",
		"password": "temporary password"}, nil)
	admin.expect(200, "PUT", "/admin/settings", map[string]any{"oidc.required": true}, nil)
	newC().expectCode(403, "sso_required", "POST", "/auth/login", map[string]string{"email": "m@org.test", "password": "temporary password"})
	newC().expect(200, "POST", "/auth/login", map[string]string{"email": "a@org.test", "password": "permanent password"}, nil)
	newC().expect(400, "POST", "/auth/login", map[string]string{"email": "m@org.test", "password": "wrong password"}, nil) // no hint without the password

	// A domain belongs to one organization.
	var other store.Tenant
	platform.expect(201, "POST", "/platform/tenants", map[string]string{"name": "Other", "admin_name": "B",
		"admin_email": "b@other.test", "admin_password": "temporary password"}, &other)
	b := newC()
	b.expect(200, "POST", "/auth/login", map[string]string{"email": "b@other.test", "password": "temporary password"}, nil)
	b.expect(200, "POST", "/me/password", map[string]string{"current_password": "temporary password", "new_password": "permanent password"}, nil)
	b.expect(400, "PUT", "/admin/settings", map[string]any{"oidc.domains": "org.test"}, nil)
	b.expect(200, "PUT", "/admin/settings", map[string]any{"oidc.domains": "other.test"}, nil)

	// The platform can turn single sign-on off for every organization.
	platform.expect(200, "PUT", "/platform/settings", map[string]any{"auth.allow_org_oidc": false}, nil)
	if code := ssoSignIn(t, newC(), "a@org.test"); !strings.HasPrefix(code, "start:") {
		t.Fatalf("single sign-on while the platform forbids it: %q", code)
	}
	admin.expect(403, "POST", "/admin/oidc/test", map[string]string{"issuer": idp.URL}, nil)
	_ = st
}

func TestTrustedProxies(t *testing.T) {
	platform, _, _, _, newC := setupOrg(t)
	login := func(headers map[string]string) (ip string, secure bool) {
		t.Helper()
		c := newC()
		b, _ := json.Marshal(map[string]string{"email": "a@org.test", "password": "permanent password"})
		req, _ := http.NewRequest("POST", c.srv.URL+"/api/v1/auth/login", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := c.hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("login: %d", resp.StatusCode)
		}
		if secure = strings.Contains(resp.Header.Get("Set-Cookie"), "Secure"); secure {
			return "", true // the cookie jar keeps Secure cookies for https only
		}
		var sessions []store.Session
		c.expect(200, "GET", "/me/sessions", nil, &sessions)
		return sessions[0].IP, secure
	}
	fwd := map[string]string{"X-Forwarded-For": "198.51.100.7, 203.0.113.9"}
	https := map[string]string{"X-Forwarded-Proto": "https"}

	// Not trusted: the headers are ignored.
	if ip, _ := login(fwd); ip != "127.0.0.1" {
		t.Fatalf("untrusted proxy headers were used: %s", ip)
	}
	if _, secure := login(https); secure {
		t.Fatal("an untrusted X-Forwarded-Proto made the cookie Secure")
	}
	platform.expect(400, "PUT", "/platform/settings", map[string]any{"network.trusted_proxies": "0.0.0.0/0"}, nil)
	platform.expect(400, "PUT", "/platform/settings", map[string]any{"network.trusted_proxies": "proxy.example"}, nil)
	platform.expect(200, "PUT", "/platform/settings", map[string]any{"network.trusted_proxies": "127.0.0.1, 10.0.0.0/8"}, nil)

	// Trusted: the rightmost address that is not a trusted proxy is the
	// client; addresses the client wrote further left are ignored.
	if ip, _ := login(fwd); ip != "203.0.113.9" {
		t.Fatalf("trusted proxy: %s", ip)
	}
	if _, secure := login(https); !secure {
		t.Fatal("HTTPS at a trusted proxy does not make the cookie Secure")
	}
	if ip, _ := login(map[string]string{"X-Forwarded-For": "1.2.3.4, 203.0.113.9, 10.1.1.1"}); ip != "203.0.113.9" {
		t.Fatalf("a chain of trusted proxies: %s", ip)
	}
	if ip, _ := login(map[string]string{"X-Forwarded-For": "garbage"}); ip != "127.0.0.1" {
		t.Fatalf("an invalid header: %s", ip)
	}
}
