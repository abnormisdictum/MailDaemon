// Package webauthntest is a software passkey for tests. It is never linked
// into the server.
package webauthntest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math/big"
	"sort"

	"github.com/abnormisdictum/maildaemon/internal/webauthn"
)

var b64 = base64.RawURLEncoding

// Flags in authenticator data.
const (
	UP = 0x01 // user present
	UV = 0x04 // user verified
	at = 0x40
)

// Authenticator holds one passkey.
type Authenticator struct {
	Alg    int
	Signer crypto.Signer
	CredID []byte
	Count  uint32
	UserID []byte // returned as the user handle
}

// New creates a passkey with a fresh key for alg (webauthn.AlgES256, ...).
func New(alg int) (*Authenticator, error) {
	a := &Authenticator{Alg: alg, CredID: make([]byte, 16)}
	rand.Read(a.CredID)
	var err error
	switch alg {
	case webauthn.AlgES256:
		a.Signer, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case webauthn.AlgEdDSA:
		_, a.Signer, err = ed25519.GenerateKey(rand.Reader)
	default:
		a.Signer, err = rsa.GenerateKey(rand.Reader, 2048)
	}
	return a, err
}

// Encode is a minimal CBOR encoder for ints, byte and text strings and maps.
func Encode(v any) []byte {
	head := func(major byte, n uint64) []byte {
		switch {
		case n < 24:
			return []byte{major<<5 | byte(n)}
		case n < 256:
			return []byte{major<<5 | 24, byte(n)}
		case n < 65536:
			return []byte{major<<5 | 25, byte(n >> 8), byte(n)}
		}
		b := []byte{major<<5 | 26, 0, 0, 0, 0}
		binary.BigEndian.PutUint32(b[1:], uint32(n))
		return b
	}
	switch v := v.(type) {
	case int:
		if v >= 0 {
			return head(0, uint64(v))
		}
		return head(1, uint64(-1-v))
	case []byte:
		return append(head(2, uint64(len(v))), v...)
	case string:
		return append(head(3, uint64(len(v))), v...)
	case map[any]any:
		keys := make([]any, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return string(Encode(keys[i])) < string(Encode(keys[j])) })
		out := head(5, uint64(len(v)))
		for _, k := range keys {
			out = append(out, Encode(k)...)
			out = append(out, Encode(v[k])...)
		}
		return out
	}
	panic("webauthntest: cannot encode")
}

func pad32(b *big.Int) []byte { out := make([]byte, 32); b.FillBytes(out); return out }

// COSE returns the public key as a COSE_Key.
func (a *Authenticator) COSE() []byte {
	switch k := a.Signer.Public().(type) {
	case *ecdsa.PublicKey:
		return Encode(map[any]any{1: 2, 3: webauthn.AlgES256, -1: 1, -2: pad32(k.X), -3: pad32(k.Y)})
	case ed25519.PublicKey:
		return Encode(map[any]any{1: 1, 3: webauthn.AlgEdDSA, -1: 6, -2: []byte(k)})
	case *rsa.PublicKey:
		return Encode(map[any]any{1: 3, 3: webauthn.AlgRS256, -1: k.N.Bytes(), -2: big.NewInt(int64(k.E)).Bytes()})
	}
	return nil
}

func (a *Authenticator) authData(rpID string, flags byte, attested bool) []byte {
	h := sha256.Sum256([]byte(rpID))
	b := append(h[:], flags, 0, 0, 0, 0)
	binary.BigEndian.PutUint32(b[33:], a.Count)
	if attested {
		b = append(b, make([]byte, 16)...)
		b = append(b, byte(len(a.CredID)>>8), byte(len(a.CredID)))
		b = append(b, a.CredID...)
		b = append(b, a.COSE()...)
	}
	return b
}

func clientJSON(typ string, challenge []byte, origin string) []byte {
	j, _ := json.Marshal(map[string]any{"type": typ, "challenge": b64.EncodeToString(challenge), "origin": origin})
	return j
}

// Create answers navigator.credentials.create().
func (a *Authenticator) Create(rpID, origin string, challenge []byte, flags byte) *webauthn.RegistrationResponse {
	r := &webauthn.RegistrationResponse{ID: b64.EncodeToString(a.CredID), RawID: b64.EncodeToString(a.CredID), Type: "public-key"}
	r.Response.ClientDataJSON = b64.EncodeToString(clientJSON("webauthn.create", challenge, origin))
	att := Encode(map[any]any{"fmt": "none", "attStmt": map[any]any{}, "authData": a.authData(rpID, flags|at, true)})
	r.Response.AttestationObject = b64.EncodeToString(att)
	return r
}

// Get answers navigator.credentials.get().
func (a *Authenticator) Get(rpID, origin string, challenge []byte, flags byte) (*webauthn.AssertionResponse, error) {
	ad := a.authData(rpID, flags, false)
	cdj := clientJSON("webauthn.get", challenge, origin)
	h := sha256.Sum256(cdj)
	msg := append(append([]byte(nil), ad...), h[:]...)
	var sig []byte
	var err error
	if a.Alg == webauthn.AlgEdDSA {
		sig, err = a.Signer.Sign(rand.Reader, msg, crypto.Hash(0))
	} else {
		d := sha256.Sum256(msg)
		sig, err = a.Signer.Sign(rand.Reader, d[:], crypto.SHA256)
	}
	if err != nil {
		return nil, err
	}
	r := &webauthn.AssertionResponse{ID: b64.EncodeToString(a.CredID), RawID: b64.EncodeToString(a.CredID), Type: "public-key"}
	r.Response.ClientDataJSON = b64.EncodeToString(cdj)
	r.Response.AuthenticatorData = b64.EncodeToString(ad)
	r.Response.Signature = b64.EncodeToString(sig)
	r.Response.UserHandle = b64.EncodeToString(a.UserID)
	return r, nil
}
