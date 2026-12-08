package oidc

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/oidc/oidctest"
)

var testPolicy = Policy{AllowLoopback: true}

// signIn runs the browser part of a sign-in against the fake provider and
// returns the code and state it sends back.
func signIn(t *testing.T, authURL string) (code, state string) {
	t.Helper()
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := hc.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode != http.StatusFound {
		t.Fatalf("authorize: %d %v", resp.StatusCode, err)
	}
	return loc.Query().Get("code"), loc.Query().Get("state")
}

func TestSignInFlow(t *testing.T) {
	idp := oidctest.New()
	defer idp.Close()
	yes := true
	idp.User = oidctest.User{Subject: "u-1", Email: "Ann@Example.com", Name: "Ann", EmailVerified: &yes}

	var cache Cache
	ctx := context.Background()
	pr, err := cache.Discover(ctx, idp.URL+"/", testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	for _, alg := range []string{"RS256", "ES256"} {
		idp.Alg = alg
		verifier, nonce, state := Random(32), Random(16), Random(16)
		code, gotState := signIn(t, pr.AuthCodeURL(idp.ClientID, "https://md.example/cb", state, nonce, verifier, "ann@example.com"))
		if gotState != state {
			t.Fatal("state not returned")
		}
		tok, err := pr.Exchange(ctx, idp.ClientID, idp.Secret, "https://md.example/cb", code, verifier)
		if err != nil {
			t.Fatal(err)
		}
		c, err := pr.Verify(ctx, tok, idp.ClientID, nonce, time.Now())
		if err != nil {
			t.Fatalf("%s: %v", alg, err)
		}
		if c.Subject != "u-1" || c.Email != "Ann@Example.com" || c.EmailVerified == nil || !*c.EmailVerified || c.Name != "Ann" {
			t.Fatalf("claims: %+v", c)
		}
	}

	// A code works once, and only with its verifier and the right secret.
	verifier, nonce := Random(32), Random(16)
	code, _ := signIn(t, pr.AuthCodeURL(idp.ClientID, "https://md.example/cb", "s", nonce, verifier, ""))
	if _, err := pr.Exchange(ctx, idp.ClientID, "wrong", "https://md.example/cb", code, verifier); err == nil {
		t.Fatal("wrong client secret accepted")
	}
	code, _ = signIn(t, pr.AuthCodeURL(idp.ClientID, "https://md.example/cb", "s", nonce, verifier, ""))
	if _, err := pr.Exchange(ctx, idp.ClientID, idp.Secret, "https://md.example/cb", code, Random(32)); err == nil {
		t.Fatal("wrong PKCE verifier accepted")
	}
}

func TestVerifyRejects(t *testing.T) {
	idp := oidctest.New()
	defer idp.Close()
	var cache Cache
	ctx := context.Background()
	pr, err := cache.Discover(ctx, idp.URL, testPolicy)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	base := func() map[string]any {
		return map[string]any{"iss": idp.URL, "aud": idp.ClientID, "sub": "u", "nonce": "n",
			"iat": now.Unix(), "exp": now.Add(time.Minute).Unix()}
	}
	if _, err := pr.Verify(ctx, idp.Sign(base()), idp.ClientID, "n", now); err != nil {
		t.Fatalf("a valid token is rejected: %v", err)
	}
	cases := map[string]func(map[string]any){
		"wrong issuer":   func(c map[string]any) { c["iss"] = "https://evil.example" },
		"wrong audience": func(c map[string]any) { c["aud"] = "other-app" },
		"azp of another": func(c map[string]any) { c["aud"] = []string{idp.ClientID, "x"}; c["azp"] = "x" },
		"expired":        func(c map[string]any) { c["exp"] = now.Add(-time.Hour).Unix() },
		"no expiry":      func(c map[string]any) { delete(c, "exp") },
		"future":         func(c map[string]any) { c["iat"] = now.Add(time.Hour).Unix() },
		"wrong nonce":    func(c map[string]any) { c["nonce"] = "other" },
		"no subject":     func(c map[string]any) { c["sub"] = "" },
	}
	for name, change := range cases {
		c := base()
		change(c)
		if _, err := pr.Verify(ctx, idp.Sign(c), idp.ClientID, "n", now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	good := idp.Sign(base())
	parts := strings.Split(good, ".")
	forged := []string{
		// The payload changed after signing.
		parts[0] + "." + strings.TrimRight(parts[1], "A") + "B." + parts[2],
		// "none" and HMAC (which would use the public key as a secret).
		"eyJhbGciOiJub25lIn0." + parts[1] + ".",
		"eyJhbGciOiJIUzI1NiIsImtpZCI6ImsxIn0." + parts[1] + "." + parts[2],
		"not-a-token",
	}
	for i, tok := range forged {
		if _, err := pr.Verify(ctx, tok, idp.ClientID, "n", now); err == nil {
			t.Errorf("forged token %d accepted", i)
		}
	}

	// After the provider rotates its keys, new tokens still verify (the key
	// set is reloaded for an unknown key id, at most once a minute).
	pr.mu.Lock()
	pr.keysAt = time.Time{}
	pr.mu.Unlock()
	idp.Rotate()
	if _, err := pr.Verify(ctx, idp.Sign(base()), idp.ClientID, "n", now); err != nil {
		t.Fatalf("after key rotation: %v", err)
	}
}

func TestDiscoveryPolicy(t *testing.T) {
	idp := oidctest.New()
	defer idp.Close()
	var cache Cache
	ctx := context.Background()
	var oe *Error
	// Loopback is never allowed outside tests, and plain http only with
	// private networks allowed.
	if _, err := cache.Discover(ctx, idp.URL, Policy{}); !errors.As(err, &oe) || !strings.Contains(err.Error(), "https") {
		t.Fatalf("http provider without private networks: %v", err)
	}
	if _, err := cache.Discover(ctx, idp.URL, Policy{AllowPrivate: true}); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("loopback provider: %v", err)
	}
	if _, err := cache.Discover(ctx, "https://10.1.2.3", Policy{}); err == nil || !strings.Contains(err.Error(), "private network") {
		t.Fatalf("private provider: %v", err)
	}
	// The provider must call itself by the configured issuer.
	if _, err := cache.Discover(ctx, idp.URL+"/other", testPolicy); err == nil {
		t.Fatal("an issuer mismatch was accepted")
	}
}
