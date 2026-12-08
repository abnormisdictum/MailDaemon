// Package webauthn verifies passkey (WebAuthn) registrations and sign-ins.
//
// It is deliberately small: attestation is "none" (MailDaemon does not need
// to know which device made a key), and the supported key types are ES256,
// EdDSA and RS256, which cover every current passkey provider.
package webauthn

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/big"
)

// COSE algorithm identifiers.
const (
	AlgES256 = -7
	AlgEdDSA = -8
	AlgRS256 = -257
)

// Algorithms lists the supported algorithms in order of preference.
var Algorithms = []int{AlgES256, AlgEdDSA, AlgRS256}

var b64 = base64.RawURLEncoding

// Error is a verification failure; its message is safe to show.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func fail(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...)} }

// RP is the relying party: this MailDaemon, as the browser sees it.
type RP struct {
	ID      string   // a domain name, such as mail.example.com
	Name    string   // shown by the browser
	Origins []string // accepted origins, such as https://mail.example.com
}

// NewChallenge returns 32 random bytes.
func NewChallenge() ([]byte, error) {
	c := make([]byte, 32)
	_, err := rand.Read(c)
	return c, err
}

// Credential is a verified new passkey.
type Credential struct {
	ID        []byte
	PublicKey []byte // COSE_Key, as stored
	SignCount uint32
}

// RegistrationResponse is the browser's PublicKeyCredential from create(),
// with binary fields in base64url.
type RegistrationResponse struct {
	ID       string `json:"id"`
	RawID    string `json:"rawId"`
	Type     string `json:"type"`
	Response struct {
		ClientDataJSON    string `json:"clientDataJSON"`
		AttestationObject string `json:"attestationObject"`
	} `json:"response"`
}

// AssertionResponse is the browser's PublicKeyCredential from get().
type AssertionResponse struct {
	ID       string `json:"id"`
	RawID    string `json:"rawId"`
	Type     string `json:"type"`
	Response struct {
		ClientDataJSON    string `json:"clientDataJSON"`
		AuthenticatorData string `json:"authenticatorData"`
		Signature         string `json:"signature"`
		UserHandle        string `json:"userHandle"`
	} `json:"response"`
}

type clientData struct {
	Type        string `json:"type"`
	Challenge   string `json:"challenge"`
	Origin      string `json:"origin"`
	CrossOrigin bool   `json:"crossOrigin"`
}

func (rp *RP) checkClientData(raw []byte, typ string, challenge []byte) error {
	var cd clientData
	if err := json.Unmarshal(raw, &cd); err != nil {
		return fail("The browser sent unreadable passkey data.")
	}
	if cd.Type != typ {
		return fail("The browser sent the wrong kind of passkey response.")
	}
	got, err := b64.DecodeString(cd.Challenge)
	if err != nil || subtle.ConstantTimeCompare(got, challenge) != 1 {
		return fail("The passkey request expired or was already used. Try again.")
	}
	if cd.CrossOrigin {
		return fail("Passkeys cannot be used from an embedded page.")
	}
	for _, o := range rp.Origins {
		if cd.Origin == o {
			return nil
		}
	}
	return fail("The passkey was used at %s, but this server expects %v. If MailDaemon is behind a reverse proxy, set Public address in the platform settings.", cd.Origin, rp.Origins)
}

const (
	flagUP = 0x01 // user present
	flagUV = 0x04 // user verified
	flagAT = 0x40 // attested credential data included
)

type authData struct {
	rpIDHash  []byte
	flags     byte
	signCount uint32
	credID    []byte
	coseKey   []byte
}

func parseAuthData(b []byte) (*authData, error) {
	if len(b) < 37 {
		return nil, fail("The passkey sent too little data.")
	}
	a := &authData{rpIDHash: b[:32], flags: b[32], signCount: binary.BigEndian.Uint32(b[33:37])}
	if a.flags&flagAT != 0 {
		rest := b[37:]
		if len(rest) < 18 {
			return nil, fail("The passkey sent incomplete credential data.")
		}
		n := int(binary.BigEndian.Uint16(rest[16:18]))
		if n == 0 || n > 1023 || len(rest) < 18+n {
			return nil, fail("The passkey sent an invalid credential id.")
		}
		a.credID = rest[18 : 18+n]
		_, used, err := cborDecode(rest[18+n:])
		if err != nil {
			return nil, fail("The passkey sent an unreadable public key.")
		}
		a.coseKey = rest[18+n : 18+n+used]
	}
	return a, nil
}

func (rp *RP) checkAuthData(a *authData, requireUV bool) error {
	want := sha256.Sum256([]byte(rp.ID))
	if !bytes.Equal(a.rpIDHash, want[:]) {
		return fail("The passkey belongs to a different site than %s.", rp.ID)
	}
	if a.flags&flagUP == 0 {
		return fail("The passkey did not confirm that you are present.")
	}
	if requireUV && a.flags&flagUV == 0 {
		return fail("The passkey did not verify you with a PIN, fingerprint or face. Use a passkey that does.")
	}
	return nil
}

// VerifyRegistration checks a create() response against the challenge.
func (rp *RP) VerifyRegistration(r *RegistrationResponse, challenge []byte, requireUV bool) (*Credential, error) {
	cdj, err := b64.DecodeString(r.Response.ClientDataJSON)
	if err != nil {
		return nil, fail("The browser sent unreadable passkey data.")
	}
	if err := rp.checkClientData(cdj, "webauthn.create", challenge); err != nil {
		return nil, err
	}
	att, err := b64.DecodeString(r.Response.AttestationObject)
	if err != nil {
		return nil, fail("The browser sent an unreadable attestation.")
	}
	v, _, err := cborDecode(att)
	m, ok := v.(map[any]any)
	if err != nil || !ok {
		return nil, fail("The browser sent an unreadable attestation.")
	}
	raw, ok := m["authData"].([]byte)
	if !ok {
		return nil, fail("The attestation has no authenticator data.")
	}
	a, err := parseAuthData(raw)
	if err != nil {
		return nil, err
	}
	if err := rp.checkAuthData(a, requireUV); err != nil {
		return nil, err
	}
	if a.credID == nil {
		return nil, fail("The passkey sent no credential.")
	}
	if _, err := parseKey(a.coseKey); err != nil {
		return nil, err
	}
	if rawID, err := b64.DecodeString(r.RawID); err != nil || !bytes.Equal(rawID, a.credID) {
		return nil, fail("The credential id does not match the passkey data.")
	}
	return &Credential{ID: a.credID, PublicKey: a.coseKey, SignCount: a.signCount}, nil
}

// VerifyAssertion checks a get() response against the stored public key and
// signature counter, and returns the new counter.
func (rp *RP) VerifyAssertion(r *AssertionResponse, challenge, publicKey []byte, storedCount uint32, requireUV bool) (uint32, error) {
	cdj, err := b64.DecodeString(r.Response.ClientDataJSON)
	if err != nil {
		return 0, fail("The browser sent unreadable passkey data.")
	}
	if err := rp.checkClientData(cdj, "webauthn.get", challenge); err != nil {
		return 0, err
	}
	rawAuth, err1 := b64.DecodeString(r.Response.AuthenticatorData)
	sig, err2 := b64.DecodeString(r.Response.Signature)
	if err1 != nil || err2 != nil {
		return 0, fail("The browser sent an unreadable passkey signature.")
	}
	a, err := parseAuthData(rawAuth)
	if err != nil {
		return 0, err
	}
	if err := rp.checkAuthData(a, requireUV); err != nil {
		return 0, err
	}
	key, err := parseKey(publicKey)
	if err != nil {
		return 0, err
	}
	cdHash := sha256.Sum256(cdj)
	if !key.verify(append(append([]byte(nil), rawAuth...), cdHash[:]...), sig) {
		return 0, fail("The passkey signature is not valid.")
	}
	// Synced passkeys always report 0; otherwise the counter must grow, or
	// the key may have been cloned.
	if (a.signCount != 0 || storedCount != 0) && a.signCount <= storedCount {
		return 0, fail("This passkey's counter went backwards, which can mean it was copied. Remove it and add it again.")
	}
	return a.signCount, nil
}

// CredentialID decodes an assertion's credential id.
func (r *AssertionResponse) CredentialID() ([]byte, error) { return b64.DecodeString(r.RawID) }

// UserHandle decodes the user handle a discoverable passkey returns.
func (r *AssertionResponse) UserHandle() []byte {
	b, _ := b64.DecodeString(r.Response.UserHandle)
	return b
}

type publicKey struct {
	alg int
	ec  *ecdsa.PublicKey
	ed  ed25519.PublicKey
	rsa *rsa.PublicKey
}

func (k *publicKey) verify(msg, sig []byte) bool {
	switch k.alg {
	case AlgES256:
		h := sha256.Sum256(msg)
		return ecdsa.VerifyASN1(k.ec, h[:], sig)
	case AlgEdDSA:
		return ed25519.Verify(k.ed, msg, sig)
	case AlgRS256:
		h := sha256.Sum256(msg)
		return rsa.VerifyPKCS1v15(k.rsa, crypto.SHA256, h[:], sig) == nil
	}
	return false
}

func parseKey(cose []byte) (*publicKey, error) {
	v, _, err := cborDecode(cose)
	m, ok := v.(map[any]any)
	if err != nil || !ok {
		return nil, fail("The passkey's public key is unreadable.")
	}
	i := func(k int64) int64 { n, _ := m[k].(int64); return n }
	bs := func(k int64) []byte { b, _ := m[k].([]byte); return b }
	kty, alg := i(1), i(3)
	switch {
	case kty == 2 && alg == AlgES256 && i(-1) == 1:
		x, y := bs(-2), bs(-3)
		if len(x) != 32 || len(y) != 32 {
			break
		}
		pk := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
		if !pk.Curve.IsOnCurve(pk.X, pk.Y) {
			break
		}
		return &publicKey{alg: AlgES256, ec: pk}, nil
	case kty == 1 && alg == AlgEdDSA && i(-1) == 6:
		if x := bs(-2); len(x) == ed25519.PublicKeySize {
			return &publicKey{alg: AlgEdDSA, ed: ed25519.PublicKey(x)}, nil
		}
	case kty == 3 && alg == AlgRS256:
		n, e := bs(-1), bs(-2)
		if len(n) < 256 || len(e) == 0 || len(e) > 4 {
			break
		}
		exp := 0
		for _, c := range e {
			exp = exp<<8 | int(c)
		}
		return &publicKey{alg: AlgRS256, rsa: &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: exp}}, nil
	}
	return nil, fail("This passkey uses an unsupported key type. Supported: ES256, EdDSA and RS256.")
}
