package webauthn_test

import (
	"strings"
	"testing"

	"github.com/abnormisdictum/maildaemon/internal/webauthn"
	wt "github.com/abnormisdictum/maildaemon/internal/webauthn/webauthntest"
)

var rp = &webauthn.RP{ID: "mail.example.com", Name: "MailDaemon", Origins: []string{"https://mail.example.com"}}

func newKey(t *testing.T, alg int) *wt.Authenticator {
	a, err := wt.New(alg)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func get(t *testing.T, a *wt.Authenticator, rpID, origin string, ch []byte, flags byte) *webauthn.AssertionResponse {
	r, err := a.Get(rpID, origin, ch, flags)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRoundTrip(t *testing.T) {
	for _, alg := range webauthn.Algorithms {
		a := newKey(t, alg)
		ch, _ := webauthn.NewChallenge()
		cred, err := rp.VerifyRegistration(a.Create(rp.ID, rp.Origins[0], ch, wt.UP|wt.UV), ch, true)
		if err != nil {
			t.Fatalf("alg %d register: %v", alg, err)
		}
		a.Count = 5
		ch2, _ := webauthn.NewChallenge()
		n, err := rp.VerifyAssertion(get(t, a, rp.ID, rp.Origins[0], ch2, wt.UP|wt.UV), ch2, cred.PublicKey, 0, true)
		if err != nil || n != 5 {
			t.Fatalf("alg %d assert: %d %v", alg, n, err)
		}
		if _, err := rp.VerifyAssertion(get(t, a, rp.ID, rp.Origins[0], ch2, wt.UP|wt.UV), ch2, cred.PublicKey, 5, true); err == nil {
			t.Errorf("alg %d: counter replay accepted", alg)
		}
	}
}

func TestRejections(t *testing.T) {
	a := newKey(t, webauthn.AlgES256)
	ch, _ := webauthn.NewChallenge()
	other, _ := webauthn.NewChallenge()
	expect := func(name string, err error, frag string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), frag) {
			t.Errorf("%s: got %v, want %q", name, err, frag)
		}
	}
	_, err := rp.VerifyRegistration(a.Create(rp.ID, rp.Origins[0], other, wt.UP|wt.UV), ch, true)
	expect("challenge", err, "expired")
	_, err = rp.VerifyRegistration(a.Create(rp.ID, "https://evil.example", ch, wt.UP|wt.UV), ch, true)
	expect("origin", err, "expects")
	_, err = rp.VerifyRegistration(a.Create("evil.example", rp.Origins[0], ch, wt.UP|wt.UV), ch, true)
	expect("rpid", err, "different site")
	_, err = rp.VerifyRegistration(a.Create(rp.ID, rp.Origins[0], ch, wt.UP), ch, true)
	expect("uv", err, "PIN")
	if _, err = rp.VerifyRegistration(a.Create(rp.ID, rp.Origins[0], ch, wt.UP), ch, false); err != nil {
		t.Errorf("UP only without UV required: %v", err)
	}
	cred, _ := rp.VerifyRegistration(a.Create(rp.ID, rp.Origins[0], ch, wt.UP|wt.UV), ch, true)
	r := get(t, a, rp.ID, rp.Origins[0], ch, wt.UP|wt.UV)
	r.Response.Signature = r.Response.Signature[:len(r.Response.Signature)-2] + "AA"
	_, err = rp.VerifyAssertion(r, ch, cred.PublicKey, 0, true)
	expect("signature", err, "not valid")
	b := newKey(t, webauthn.AlgES256)
	_, err = rp.VerifyAssertion(get(t, b, rp.ID, rp.Origins[0], ch, wt.UP|wt.UV), ch, cred.PublicKey, 0, true)
	expect("wrong key", err, "not valid")
}
