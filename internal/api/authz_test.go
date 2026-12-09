package api

// Authorization tests for every API route: which routes are public, that
// every other route needs a session and the right role, and that no route
// lets one user reach another user's mail by its id.

import (
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/abnormisdictum/maildaemon/internal/store"
)

type route struct {
	method, path string // path without /api/v1
	level        string // "public", or the authed access level
}

var routeRE = regexp.MustCompile(`mux\.HandleFunc\("(GET|POST|PUT|PATCH|DELETE) /api/v1(/[^"]*)", (?:s\.handle\(|s\.authed\((\w+),)`)

// apiRoutes reads the routes from api.go, so a new route cannot escape
// these tests.
func apiRoutes(t *testing.T) []route {
	t.Helper()
	src, err := os.ReadFile("api.go")
	if err != nil {
		t.Fatal(err)
	}
	var out []route
	for _, m := range routeRE.FindAllStringSubmatch(string(src), -1) {
		level := m[3]
		if level == "" {
			level = "public"
		}
		out = append(out, route{m[1], m[2], level})
	}
	// Every /api/v1 route must be one of the two kinds above.
	if all := strings.Count(string(src), `mux.HandleFunc("`) - 4; all != len(out) { // healthz, readyz, /oauth/authorize, the /api/ catch-all
		t.Fatalf("found %d API routes, but api.go registers %d: a route uses neither s.handle nor s.authed", len(out), all)
	}
	if len(out) < 80 {
		t.Fatalf("only %d routes found: the pattern no longer matches api.go", len(out))
	}
	return out
}

// publicRoutes are the only routes that work without a session.
var publicRoutes = map[string]bool{
	"GET /bootstrap": true, "POST /setup": true, "POST /auth/login": true, "POST /auth/logout": true,
	"POST /auth/mfa": true, "POST /auth/passkey/options": true, "POST /auth/passkey": true,
	"POST /auth/oidc/start": true, "GET /auth/oidc/callback": true, "POST /auth/oidc/app": true,
}

func (r route) key() string { return r.method + " " + r.path }

func (r route) with(id string) string { return strings.ReplaceAll(r.path, "{id}", id) }

func body(method string) any {
	if method == "GET" || method == "DELETE" {
		return nil
	}
	return map[string]any{}
}

func TestEveryRouteRequiresAuthorization(t *testing.T) {
	routes := apiRoutes(t)
	public := map[string]bool{}
	for _, r := range routes {
		if r.level == "public" {
			public[r.key()] = true
		}
	}
	for k := range public {
		if !publicRoutes[k] {
			t.Errorf("%s is public but not on the list of public routes", k)
		}
	}
	for k := range publicRoutes {
		if !public[k] {
			t.Errorf("%s is listed as public but is not registered as public", k)
		}
	}

	o := setupOrgMail(t)
	anon := newClient(t, o.user.srv)
	// A plain member of the same organization.
	o.user.expect(201, "POST", "/admin/users", map[string]string{"email": "eve@org.test", "name": "Eve", "role": "user",
		"password": "temporary password"}, nil)
	eve := newClient(t, o.user.srv)
	eve.expect(200, "POST", "/auth/login", map[string]string{"email": "eve@org.test", "password": "temporary password"}, nil)
	eve.expect(200, "POST", "/me/password", map[string]string{"current_password": "temporary password", "new_password": "eve's own password"}, nil)

	for _, r := range routes {
		if r.level == "public" {
			continue
		}
		path := r.with(store.NewID())
		// Without a session: 401, before anything else happens.
		anon.expectCode(401, "unauthenticated", r.method, path, body(r.method))
		// With the wrong role: 403.
		switch r.level {
		case "tenantAdmin":
			eve.expect(403, r.method, path, body(r.method), nil)
		case "platformAdmin":
			eve.expect(403, r.method, path, body(r.method), nil)
			o.user.expect(403, r.method, path, body(r.method), nil) // an organization admin
		}
	}
}

// TestNoRouteReachesAnotherUsersMail tries every route that takes an id with
// the ids of another user's account, folder, message, part, rule and
// session, and checks that nothing is revealed or changed.
func TestNoRouteReachesAnotherUsersMail(t *testing.T) {
	o := setupOrgMail(t)
	owner := o.user
	owner.expect(201, "POST", "/admin/users", map[string]string{"email": "eve@org.test", "name": "Eve", "role": "user",
		"password": "temporary password"}, nil)
	eve := newClient(t, owner.srv)
	eve.expect(200, "POST", "/auth/login", map[string]string{"email": "eve@org.test", "password": "temporary password"}, nil)
	eve.expect(200, "POST", "/me/password", map[string]string{"current_password": "temporary password", "new_password": "eve's own password"}, nil)

	msgID := o.ids["Invoice 1"]
	var detail struct {
		Seen  bool
		Parts []struct{ ID string }
	}
	owner.expect(200, "GET", "/mail/messages/"+msgID, nil, &detail)
	partID := detail.Parts[0].ID
	ruleBody := map[string]any{"name": "Bills", "conditions": []map[string]string{{"field": "subject", "op": "contains", "value": "Invoice"}},
		"actions": []map[string]any{{"type": "move", "mailbox_id": o.bills.ID}}}
	var rule store.Rule
	owner.expect(201, "POST", "/mail/rules", ruleBody, &rule)
	var sessions []store.Session
	owner.expect(200, "GET", "/me/sessions", nil, &sessions)
	sessionID := sessions[0].ID

	// The owner's ids, by path, with a body that would succeed for the owner.
	type attempt struct {
		query      string
		body       any
		idempotent bool // answers 204 for any id, without effect on others
	}
	attempts := map[string]attempt{
		"PUT /mail/accounts/{id}": {body: map[string]any{"name": "Taken", "email": "eve@x.test", "in_protocol": "imap", "in_host": "h",
			"in_port": 993, "in_security": "tls", "in_username": "u", "smtp_host": "h", "smtp_port": 465, "smtp_security": "tls",
			"sync_interval_minutes": 5, "sync_enabled": true}},
		"DELETE /mail/accounts/{id}":               {},
		"POST /mail/accounts/{id}/sync":            {},
		"POST /mail/accounts/{id}/changes":         {query: "?action=discard"},
		"GET /mail/messages/{id}":                  {},
		"PATCH /mail/messages/{id}":                {body: map[string]any{"seen": true, "starred": true, "add_tags": []string{"x"}}},
		"DELETE /mail/messages/{id}":               {query: "?from=server"},
		"POST /mail/messages/{id}/move":            {body: map[string]any{"mailbox_id": o.bills.ID}},
		"GET /mail/messages/{id}/raw":              {},
		"GET /mail/messages/{id}/html":             {},
		"GET /mail/parts/{id}/content":             {},
		"GET /mail/parts/{id}/inline":              {},
		"GET /mail/parts/{id}/view":                {},
		"PATCH /mail/mailboxes/{id}":               {body: map[string]any{"name": "Taken"}},
		"DELETE /mail/mailboxes/{id}":              {},
		"PUT /mail/rules/{id}":                     {body: ruleBody},
		"DELETE /mail/rules/{id}":                  {},
		"POST /mail/rules/{id}/run":                {},
		"DELETE /me/sessions/{id}":                 {},
		"DELETE /me/passkeys/{id}":                 {},
		"PUT /me/push/devices/{id}":                {body: map[string]any{"name": "x", "endpoint": "https://ntfy.sh/upX", "p256dh": "x", "auth": "x"}},
		"DELETE /me/push/devices/{id}":             {},
		"POST /me/push/devices/{id}/test":          {},
		"DELETE /me/mcp/grants/{id}":               {}, // see TestMCP for another user's grant
		"POST /ai/proposals/{id}":                  {},
		"DELETE /ai/proposals/{id}":                {idempotent: true},
		"PATCH /admin/users/{id}":                  {}, // covered by the tenant tests
		"POST /admin/users/{id}/password":          {},
		"DELETE /admin/users/{id}":                 {},
		"POST /admin/users/{id}/mfa-reset":         {},
		"PATCH /platform/tenants/{id}":             {},
		"DELETE /platform/tenants/{id}":            {},
		"PUT /platform/tenants/{id}/membership":    {},
		"DELETE /platform/tenants/{id}/membership": {},
	}
	idFor := func(path string) string {
		switch {
		case strings.HasPrefix(path, "/mail/accounts/"):
			return o.work.ID
		case strings.HasPrefix(path, "/mail/messages/"):
			return msgID
		case strings.HasPrefix(path, "/mail/parts/"):
			return partID
		case strings.HasPrefix(path, "/mail/mailboxes/"):
			return o.bills.ID
		case strings.HasPrefix(path, "/mail/rules/"):
			return rule.ID
		case strings.HasPrefix(path, "/me/sessions/"):
			return sessionID
		}
		return store.NewID()
	}

	var missing []string
	for _, r := range apiRoutes(t) {
		if !strings.Contains(r.path, "{id}") {
			continue
		}
		a, ok := attempts[r.key()]
		if !ok {
			missing = append(missing, r.key())
			continue
		}
		if r.level == "tenantAdmin" || r.level == "platformAdmin" {
			continue // a member has no access at all (see the test above)
		}
		if a.body == nil {
			a.body = body(r.method)
		}
		if got := eve.do(r.method, r.with(idFor(r.path))+a.query, a.body, nil); got < 400 && !(a.idempotent && got == 204) {
			t.Errorf("%s with another user's id: status %d", r.key(), got)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		t.Fatalf("routes with an id not covered by this test: %v", missing)
	}

	// Routes that take ids in the body or query.
	var bulk struct{ Done int }
	eve.expect(200, "POST", "/mail/messages/bulk", map[string]any{"ids": []string{msgID}, "type": "delete", "from_server": true}, &bulk)
	if bulk.Done != 0 {
		t.Fatal("bulk delete reached another user's message")
	}
	bulk.Done = 0
	// Another user's folder selects nothing: "Select at least one message".
	if got := eve.do("POST", "/mail/messages/bulk", map[string]any{"filter": map[string]string{"mailbox": o.inbox.ID}, "type": "seen"}, &bulk); got != 400 || bulk.Done != 0 {
		t.Fatal("a bulk filter reached another user's folder")
	}
	var list struct{ Messages []store.MessageSummary }
	eve.expect(200, "GET", "/mail/messages?"+url.Values{"mailbox": {o.inbox.ID}, "account": {o.work.ID}}.Encode(), nil, &list)
	if len(list.Messages) != 0 {
		t.Fatal("another user's folder can be listed")
	}
	var tags []store.TagCount
	eve.expect(200, "GET", "/mail/tags", nil, &tags)
	if len(tags) != 0 {
		t.Fatal("another user's tags are listed")
	}
	for _, path := range []string{"/mail/accounts", "/mail/mailboxes", "/mail/rules"} {
		var items []map[string]any
		eve.expect(200, "GET", path, nil, &items)
		if len(items) != 0 {
			t.Fatalf("%s lists another user's data", path)
		}
	}
	eve.expect(404, "POST", "/mail/mailboxes", map[string]string{"account_id": o.work.ID, "name": "Mine now"}, nil)
	if got := eve.do("POST", "/mail/rules", ruleBody, nil); got != 400 {
		t.Fatalf("a rule moving into another user's folder: status %d", got)
	}
	if got := eve.do("POST", "/mail/rules/preview", ruleBody, nil); got != 400 {
		t.Fatalf("a rule preview with another user's folder: status %d", got)
	}
	if got := eve.do("PUT", "/me/prefs", map[string]any{"ai_scope": map[string]any{"accounts": []string{o.work.ID}}}, nil); got != 400 {
		t.Fatalf("an AI scope with another user's account: status %d", got)
	}
	if got := eve.do("POST", "/mail/send", map[string]any{"account_id": o.work.ID, "to": "x@example.com", "subject": "s", "body": "b"}, nil); got < 400 {
		t.Fatalf("sending from another user's account: status %d", got)
	}
	if got := eve.do("GET", "/mail/proxy?"+url.Values{"u": {"http://127.0.0.1/x.png"}, "k": {"image"}, "s": {"forged"}}.Encode(), nil, nil); got < 400 {
		t.Fatalf("the proxy fetched an unsigned URL: status %d", got)
	}

	// Nothing of the owner's changed.
	owner.expect(200, "GET", "/mail/messages/"+msgID, nil, &detail)
	if detail.Seen {
		t.Fatal("another user changed the message")
	}
	var accounts []store.MailAccount
	owner.expect(200, "GET", "/mail/accounts", nil, &accounts)
	var boxes []store.Mailbox
	owner.expect(200, "GET", "/mail/mailboxes", nil, &boxes)
	var rules []store.Rule
	owner.expect(200, "GET", "/mail/rules", nil, &rules)
	if len(accounts) != 2 || accounts[0].Name == "Taken" || accounts[1].Name == "Taken" || len(rules) != 1 || len(boxes) != 4 {
		t.Fatalf("another user changed the owner's data: %d accounts, %d folders, %d rules", len(accounts), len(boxes), len(rules))
	}
	for _, b := range boxes {
		if b.Name == "Taken" {
			t.Fatal("another user renamed a folder")
		}
	}
	owner.expect(200, "GET", "/me", nil, nil) // the session was not ended
}

func TestLimitIP(t *testing.T) {
	for addr, want := range map[string]string{
		"192.0.2.7:5000":                  "192.0.2.7",
		"[2001:db8:1:2:aaaa::1]:5000":     "2001:db8:1:2::/64",
		"[2001:db8:1:2:ffff:ffff::9]:443": "2001:db8:1:2::/64", // the same /64: one limit
		"[::ffff:192.0.2.7]:5000":         "192.0.2.7",
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = addr
		if got := limitIP(r); got != want {
			t.Errorf("limitIP(%s) = %s, want %s", addr, got, want)
		}
	}
}
