package api

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/mfa"
	"github.com/abnormisdictum/maildaemon/internal/store"
	"github.com/abnormisdictum/maildaemon/internal/webauthn"
	wt "github.com/abnormisdictum/maildaemon/internal/webauthn/webauthntest"
)

type problemBody struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

func (c *client) expectCode(status int, code, method, path string, body any) {
	c.t.Helper()
	var p problemBody
	if got := c.do(method, path, body, &p); got != status || p.Code != code {
		c.t.Fatalf("%s %s: got %d %q, want %d %q (%s)", method, path, got, p.Code, status, code, p.Detail)
	}
}

// setupOrg creates the platform admin and one organization with an admin.
func setupOrg(t *testing.T) (platform, admin *client, tn store.Tenant, st *store.Store, srv func() *client) {
	s, token, st := testServer(t)
	platform = newClient(t, s)
	platform.expect(201, "POST", "/setup", map[string]string{"token": token, "instance_name": "T",
		"name": "P", "email": "p@example.com", "password": "platform password"}, nil)
	platform.expect(201, "POST", "/platform/tenants", map[string]string{"name": "Org", "admin_name": "A",
		"admin_email": "a@org.test", "admin_password": "temporary password"}, &tn)
	admin = newClient(t, s)
	admin.expect(200, "POST", "/auth/login", map[string]string{"email": "a@org.test", "password": "temporary password"}, nil)
	admin.expect(200, "POST", "/me/password", map[string]string{"current_password": "temporary password", "new_password": "permanent password"}, nil)
	return platform, admin, tn, st, func() *client { return newClient(t, s) }
}

func TestPlatformAdminMemberships(t *testing.T) {
	platform, admin, tn, st, _ := setupOrg(t)

	// In system administration there is no mailbox.
	platform.expectCode(403, "no_mailbox", "GET", "/mail/accounts", nil)
	platform.expect(400, "POST", "/me/context", map[string]string{"tenant_id": tn.ID}, nil) // not a member yet

	// Join as a member and switch to the organization.
	platform.expect(200, "PUT", "/platform/tenants/"+tn.ID+"/membership", map[string]string{"role": "user"}, nil)
	platform.expect(200, "POST", "/me/context", map[string]string{"tenant_id": tn.ID}, nil)
	var me struct {
		User          store.User
		PlatformAdmin bool `json:"platform_admin"`
		Memberships   []store.Membership
		Context       string
	}
	platform.expect(200, "GET", "/me", nil, &me)
	if me.User.TenantID != tn.ID || me.User.Role != store.RoleUser || !me.PlatformAdmin || len(me.Memberships) != 1 || me.Context != tn.ID {
		t.Fatalf("me in organization: %+v", me)
	}
	var accounts []store.MailAccount
	platform.expect(200, "GET", "/mail/accounts", nil, &accounts)
	// Platform pages keep working while in an organization; organization
	// admin pages need the administrator role there.
	platform.expect(200, "GET", "/platform/tenants", nil, nil)
	platform.expect(403, "GET", "/admin/users", nil, nil)

	// Give the platform admin and the org admin a mail account each.
	var adminMe struct{ User store.User }
	admin.expect(200, "GET", "/me", nil, &adminMe)
	err := st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error {
		for _, uid := range []string{me.User.ID, adminMe.User.ID} {
			a := store.MailAccount{ID: store.NewID(), TenantID: tn.ID, UserID: uid, Name: "M " + uid[:4], Email: "m@org.test",
				InProtocol: "imap", InHost: "h", InPort: 993, InSecurity: "tls", InUsername: "u", InPassword: "x",
				SMTPHost: "h", SMTPPort: 465, SMTPSecurity: "tls", SyncIntervalMinutes: 5}
			if err := tx.CreateMailAccount(&a); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*client{platform, admin} {
		accounts = nil
		c.expect(200, "GET", "/mail/accounts", nil, &accounts)
		if len(accounts) != 1 {
			t.Fatalf("sees %d accounts, want only their own", len(accounts))
		}
	}

	// The org admin sees the platform admin, read-only.
	var users []store.User
	admin.expect(200, "GET", "/admin/users", nil, &users)
	var member *store.User
	for i := range users {
		if users[i].ID == me.User.ID {
			member = &users[i]
		}
	}
	if len(users) != 2 || member == nil || !member.PlatformMember {
		t.Fatalf("users: %+v", users)
	}
	admin.expect(404, "PATCH", "/admin/users/"+me.User.ID, map[string]any{"name": "x", "role": "user", "disabled": true}, nil)
	admin.expect(404, "DELETE", "/admin/users/"+me.User.ID, nil, nil)
	admin.expect(404, "POST", "/admin/users/"+me.User.ID+"/password", map[string]string{"password": "hijacked password"}, nil)

	// As an organization admin, the platform admin manages its users.
	platform.expect(200, "PUT", "/platform/tenants/"+tn.ID+"/membership", map[string]string{"role": "tenant_admin"}, nil)
	platform.expect(200, "GET", "/admin/users", nil, nil)
	platform.expect(200, "PATCH", "/me", map[string]string{"name": "Platform Person"}, nil)
	var sessions []any
	platform.expect(200, "GET", "/me/sessions", nil, &sessions)
	if len(sessions) != 1 {
		t.Fatalf("sessions: %d", len(sessions))
	}

	// Leaving deletes the platform admin's mail there and returns to system administration.
	platform.expect(204, "DELETE", "/platform/tenants/"+tn.ID+"/membership", nil, nil)
	platform.expectCode(403, "no_mailbox", "GET", "/mail/accounts", nil)
	var mine, theirs []store.MailAccount
	st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) (err error) {
		if mine, err = tx.ListMailAccounts(me.User.ID); err != nil {
			return err
		}
		theirs, err = tx.ListMailAccounts(adminMe.User.ID)
		return err
	})
	if len(mine) != 0 || len(theirs) != 1 {
		t.Fatalf("after leaving: %d own accounts, %d of the org admin", len(mine), len(theirs))
	}

	// Creating an organization with yourself as its first administrator.
	var t2 store.Tenant
	platform.expect(201, "POST", "/platform/tenants", map[string]string{"name": "Mine", "join_as": "tenant_admin"}, &t2)
	platform.expect(200, "POST", "/me/context", map[string]string{"tenant_id": t2.ID}, nil)
	users = nil
	platform.expect(200, "GET", "/admin/users", nil, &users)
	if len(users) != 1 || !users[0].PlatformMember {
		t.Fatalf("new org users: %+v", users)
	}
	platform.expect(400, "POST", "/platform/tenants", map[string]string{"name": "Nobody"}, nil)
}

func TestTOTPAndRecoveryCodes(t *testing.T) {
	_, admin, _, _, newC := setupOrg(t)
	login := func(c *client, pw string) (out struct {
		MFARequired bool   `json:"mfa_required"`
		Token       string `json:"mfa_token"`
		OK          bool
	}) {
		c.expect(200, "POST", "/auth/login", map[string]string{"email": "a@org.test", "password": pw}, &out)
		return
	}

	var setup struct{ Secret, URI, QR string }
	admin.expect(200, "POST", "/me/totp/setup", nil, &setup)
	if setup.Secret == "" || setup.QR == "" {
		t.Fatalf("setup: %+v", setup)
	}
	admin.expect(400, "POST", "/me/totp/enable", map[string]string{"code": "000000"}, nil)
	code, _ := mfa.Code(setup.Secret, time.Now())
	var enabled struct {
		RecoveryCodes []string `json:"recovery_codes"`
	}
	admin.expect(200, "POST", "/me/totp/enable", map[string]string{"code": code}, &enabled)
	if len(enabled.RecoveryCodes) != 10 {
		t.Fatalf("recovery codes: %v", enabled.RecoveryCodes)
	}
	admin.expect(409, "POST", "/me/totp/setup", nil, nil)

	// Signing in now needs a second step.
	c := newC()
	step := login(c, "permanent password")
	if !step.MFARequired || step.Token == "" {
		t.Fatalf("login: %+v", step)
	}
	c.expect(401, "GET", "/me", nil, nil)
	c.expect(400, "POST", "/auth/mfa", map[string]string{"mfa_token": step.Token, "code": "123456"}, nil)
	// The code used to turn the app on cannot be used again.
	c.expect(400, "POST", "/auth/mfa", map[string]string{"mfa_token": step.Token, "code": code}, nil)
	next, _ := mfa.Code(setup.Secret, time.Now().Add(mfa.Period))
	c.expect(200, "POST", "/auth/mfa", map[string]string{"mfa_token": step.Token, "code": next}, nil)
	c.expect(200, "GET", "/me", nil, nil)
	c.expect(401, "POST", "/auth/mfa", map[string]string{"mfa_token": step.Token, "code": next}, nil) // token used up

	// A recovery code works once.
	c = newC()
	step = login(c, "permanent password")
	c.expect(200, "POST", "/auth/mfa", map[string]string{"mfa_token": step.Token, "recovery_code": enabled.RecoveryCodes[0]}, nil)
	c = newC()
	step = login(c, "permanent password")
	c.expect(400, "POST", "/auth/mfa", map[string]string{"mfa_token": step.Token, "recovery_code": enabled.RecoveryCodes[0]}, nil)

	// Too many wrong codes end the sign-in.
	c = newC()
	step = login(c, "permanent password")
	for range mfaMaxTries {
		c.do("POST", "/auth/mfa", map[string]string{"mfa_token": step.Token, "code": "000000"}, nil)
	}
	c.expectCode(401, "mfa_expired", "POST", "/auth/mfa", map[string]string{"mfa_token": step.Token, "code": "000000"})

	// Removing the app needs the password.
	admin.expect(400, "DELETE", "/me/totp", map[string]string{"password": "wrong"}, nil)
	admin.expect(204, "DELETE", "/me/totp", map[string]string{"password": "permanent password"}, nil)
	if step := login(newC(), "permanent password"); step.MFARequired {
		t.Fatal("still asks for a second factor")
	}
}

func TestMFAEnforcementAndPasskeys(t *testing.T) {
	platform, admin, _, _, newC := setupOrg(t)
	platform.expect(400, "PUT", "/platform/settings", map[string]any{"auth.require_mfa": "sometimes"}, nil)
	platform.expect(200, "PUT", "/platform/settings", map[string]any{"auth.require_mfa": "everyone",
		"instance.public_url": "http://localhost"}, nil)

	// Everyone is now held at the setup screen.
	admin.expectCode(403, "mfa_setup_required", "GET", "/mail/accounts", nil)
	platform.expectCode(403, "mfa_setup_required", "GET", "/platform/tenants", nil)
	var me struct {
		MFARequired bool `json:"mfa_required"`
	}
	admin.expect(200, "GET", "/me", nil, &me)
	if !me.MFARequired {
		t.Fatal("mfa_required not reported")
	}

	// Add a passkey (a software authenticator stands in for the browser).
	key, err := wt.New(webauthn.AlgES256)
	if err != nil {
		t.Fatal(err)
	}
	var opts struct {
		ChallengeID string `json:"challenge_id"`
		PublicKey   struct {
			Challenge string
			RP        struct{ ID string } `json:"rp"`
			User      struct{ ID string } `json:"user"`
		} `json:"publicKey"`
	}
	admin.expect(200, "POST", "/me/passkeys/options", nil, &opts)
	if opts.PublicKey.RP.ID != "localhost" {
		t.Fatalf("rp id %q", opts.PublicKey.RP.ID)
	}
	ch, _ := base64.RawURLEncoding.DecodeString(opts.PublicKey.Challenge)
	key.UserID, _ = base64.RawURLEncoding.DecodeString(opts.PublicKey.User.ID)
	var reg struct {
		RecoveryCodes []string `json:"recovery_codes"`
	}
	admin.expect(201, "POST", "/me/passkeys", map[string]any{"challenge_id": opts.ChallengeID, "name": "Laptop",
		"credential": key.Create("localhost", "http://localhost", ch, wt.UP|wt.UV)}, &reg)
	if len(reg.RecoveryCodes) != 10 {
		t.Fatalf("recovery codes: %d", len(reg.RecoveryCodes))
	}
	admin.expect(200, "GET", "/mail/accounts", nil, nil)
	// A challenge works once.
	admin.expect(400, "POST", "/me/passkeys", map[string]any{"challenge_id": opts.ChallengeID, "name": "Again",
		"credential": key.Create("localhost", "http://localhost", ch, wt.UP|wt.UV)}, nil)

	// The only second factor cannot be removed while it is required.
	var sec struct {
		Passkeys []store.Passkey
		Required bool
	}
	admin.expect(200, "GET", "/me/security", nil, &sec)
	if len(sec.Passkeys) != 1 || !sec.Required {
		t.Fatalf("security: %+v", sec)
	}
	admin.expect(409, "DELETE", "/me/passkeys/"+sec.Passkeys[0].ID, map[string]string{"password": "permanent password"}, nil)

	signIn := func(c *client, token string, flags byte, want int) {
		t.Helper()
		var o struct {
			ChallengeID string                     `json:"challenge_id"`
			PublicKey   struct{ Challenge string } `json:"publicKey"`
		}
		c.expect(200, "POST", "/auth/passkey/options", map[string]string{"mfa_token": token}, &o)
		ch, _ := base64.RawURLEncoding.DecodeString(o.PublicKey.Challenge)
		key.Count++
		cred, err := key.Get("localhost", "http://localhost", ch, flags)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			c.expect(want, "POST", "/auth/mfa", map[string]any{"mfa_token": token, "challenge_id": o.ChallengeID, "credential": cred}, nil)
		} else {
			c.expect(want, "POST", "/auth/passkey", map[string]any{"challenge_id": o.ChallengeID, "credential": cred}, nil)
		}
	}

	// Passkey as the second step after the password.
	c := newC()
	var step struct {
		Token string `json:"mfa_token"`
	}
	c.expect(200, "POST", "/auth/login", map[string]string{"email": "a@org.test", "password": "permanent password"}, &step)
	signIn(c, step.Token, wt.UP, 200)
	c.expect(200, "GET", "/mail/accounts", nil, nil)

	// Passkey alone, which must verify the user.
	signIn(newC(), "", wt.UP, 400)
	c = newC()
	signIn(c, "", wt.UP|wt.UV, 200)
	c.expect(200, "GET", "/mail/accounts", nil, nil)

	// An organization admin can reset a user's second factors.
	var users []store.User
	admin.expect(200, "GET", "/admin/users", nil, &users)
	admin.expect(400, "POST", "/admin/users/"+users[0].ID+"/mfa-reset", nil, nil) // self
}

func TestStrictTransportSecurityOnlyOverHTTPS(t *testing.T) {
	h := securityHeaders(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	get := func(https bool) http.Header {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r = r.WithContext(context.WithValue(r.Context(), clientKey{}, requester{ip: "192.0.2.1", https: https}))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Header()
	}
	if got := get(true).Get("Strict-Transport-Security"); got != hsts {
		t.Fatalf("over HTTPS: %q", got)
	}
	// Sent over plain HTTP it would be ignored by browsers, and would only mislead.
	if got := get(false).Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("over HTTP: %q", got)
	}
}
