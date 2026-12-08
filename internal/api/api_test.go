package api

// Integration tests against a real PostgreSQL server. Set TEST_DATABASE_URL to
// a superuser connection URL; the test creates its own database and a
// non-superuser role (superusers bypass row-level security), and drops the
// database afterwards. Without TEST_DATABASE_URL the tests are skipped.

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	"github.com/abnormisdictum/maildaemon/internal/embedder"
	"github.com/abnormisdictum/maildaemon/internal/mailsync"
	"github.com/abnormisdictum/maildaemon/internal/seal"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
	"github.com/abnormisdictum/maildaemon/internal/tagger"
)

// lastServer is the server testServer made last (tests run one at a time).
var lastServer *Server

func testServer(t *testing.T) (*httptest.Server, string, *store.Store) {
	t.Helper()
	admin := os.Getenv("TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	adb, err := sql.Open("postgres", admin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { adb.Close() })

	b := make([]byte, 4)
	rand.Read(b)
	name := "md_test_" + hex.EncodeToString(b)
	mustExec(t, adb, `DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'md_test_app') THEN
			CREATE ROLE md_test_app LOGIN NOSUPERUSER PASSWORD 'md_test_app';
		END IF; END $$`)
	mustExec(t, adb, `CREATE DATABASE `+name+` OWNER md_test_app`)
	t.Cleanup(func() { adb.Exec(`DROP DATABASE ` + name + ` WITH (FORCE)`) })

	u, _ := url.Parse(admin)
	u.User = url.UserPassword("md_test_app", "md_test_app")
	u.Path = "/" + name
	st, err := store.Open(context.Background(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}

	sealer, _ := seal.New(make([]byte, 32))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	set := &settings.Service{Sealer: sealer}
	vectors, err := st.EnsureVectorSchema(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s := New(log, st, set, mailsync.New(log, st, set), embedder.New(log, st, set, vectors), tagger.New(log, st, set), "test", http.NotFoundHandler())
	s.proxyAllowLoopback = true // the fake remote servers in tests run on 127.0.0.1
	lastServer = s
	token, err := s.PrepareSetup(context.Background())
	if err != nil || token == "" {
		t.Fatalf("setup token: %q %v", token, err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv, token, st
}

func mustExec(t *testing.T, db *sql.DB, q string) {
	t.Helper()
	if _, err := db.Exec(q); err != nil {
		t.Fatal(err)
	}
}

type client struct {
	t   *testing.T
	srv *httptest.Server
	hc  *http.Client
}

func newClient(t *testing.T, srv *httptest.Server) *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: t, srv: srv, hc: &http.Client{Jar: jar}}
}

// do sends a JSON request and decodes the response into out (if not nil).
func (c *client) do(method, path string, body any, out any) int {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.srv.URL+"/api/v1"+path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

// stream posts a JSON request and returns the NDJSON events of the answer.
func (c *client) stream(path string, body any) []map[string]any {
	c.t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", c.srv.URL+"/api/v1"+path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "application/x-ndjson" {
		c.t.Fatalf("POST %s: %d %s", path, resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	var events []map[string]any
	dec := json.NewDecoder(resp.Body)
	for dec.More() {
		var e map[string]any
		if err := dec.Decode(&e); err != nil {
			c.t.Fatal(err)
		}
		events = append(events, e)
	}
	return events
}

func (c *client) expect(want int, method, path string, body any, out any) {
	c.t.Helper()
	if got := c.do(method, path, body, out); got != want {
		c.t.Fatalf("%s %s: got %d, want %d", method, path, got, want)
	}
}

func TestTenantIsolationAndRoles(t *testing.T) {
	srv, token, _ := testServer(t)
	platform := newClient(t, srv)

	platform.expect(400, "POST", "/setup", map[string]string{"token": "WRONG", "instance_name": "T",
		"name": "P", "email": "p@example.com", "password": "platform password"}, nil)
	platform.expect(201, "POST", "/setup", map[string]string{"token": token, "instance_name": "T",
		"name": "P", "email": "p@example.com", "password": "platform password"}, nil)
	platform.expect(409, "POST", "/setup", map[string]string{"token": token}, nil)

	for _, org := range []string{"a", "b"} {
		platform.expect(201, "POST", "/platform/tenants", map[string]string{"name": "Org " + org,
			"admin_name": "Admin " + org, "admin_email": "admin@" + org + ".test", "admin_password": "temporary password"}, nil)
	}

	login := func(email, pw string) *client {
		c := newClient(t, srv)
		c.expect(200, "POST", "/auth/login", map[string]string{"email": email, "password": pw}, nil)
		return c
	}
	a := login("admin@a.test", "temporary password")
	b := login("admin@b.test", "temporary password")

	// A temporary password must be changed before anything else.
	a.expect(403, "GET", "/admin/users", nil, nil)
	for _, c := range []*client{a, b} {
		c.expect(200, "POST", "/me/password", map[string]string{"current_password": "temporary password",
			"new_password": "permanent password"}, nil)
	}

	var usersB []store.User
	b.expect(200, "GET", "/admin/users", nil, &usersB)
	if len(usersB) != 1 {
		t.Fatalf("org b sees %d users, want 1", len(usersB))
	}
	victim := usersB[0].ID

	// Org A's admin cannot see or touch org B's users.
	var usersA []store.User
	a.expect(200, "GET", "/admin/users", nil, &usersA)
	for _, u := range usersA {
		if u.TenantID == usersB[0].TenantID {
			t.Fatal("org a sees org b's users")
		}
	}
	a.expect(404, "PATCH", "/admin/users/"+victim, map[string]any{"name": "x", "role": "user", "disabled": true}, nil)
	a.expect(404, "POST", "/admin/users/"+victim+"/password", map[string]string{"password": "hijacked password"}, nil)
	a.expect(404, "DELETE", "/admin/users/"+victim, nil, nil)

	// Organization admins cannot use platform endpoints, and vice versa.
	a.expect(403, "GET", "/platform/tenants", nil, nil)
	a.expect(403, "GET", "/platform/settings", nil, nil)
	platform.expect(403, "GET", "/admin/users", nil, nil)

	// The last administrator cannot demote themselves or be left alone.
	a.expect(403, "PATCH", "/admin/users/"+usersA[0].ID, map[string]any{"name": "A", "role": "user"}, nil)

	// Audit logs are confined to the tenant.
	var auditA []store.AuditEntry
	a.expect(200, "GET", "/admin/audit", nil, &auditA)
	for _, e := range auditA {
		if e.ActorEmail == "admin@b.test" || e.Action == "tenant.created" {
			t.Fatalf("org a sees a foreign audit entry: %+v", e)
		}
	}

	// Signed-out requests are rejected.
	newClient(t, srv).expect(401, "GET", "/me", nil, nil)
}

func TestCrossSiteRequestsRejected(t *testing.T) {
	srv, _, _ := testServer(t)
	req, _ := http.NewRequest("POST", srv.URL+"/api/v1/auth/login", bytes.NewReader([]byte(`{}`)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("got %d, want 403", resp.StatusCode)
	}

	req, _ = http.NewRequest("POST", srv.URL+"/api/v1/auth/login", bytes.NewReader([]byte(`email=a`)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("form post: got %d, want 415", resp.StatusCode)
	}
}
