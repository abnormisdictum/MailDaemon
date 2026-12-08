// Package oidctest is a fake OpenID Connect provider for tests.
package oidctest

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Provider is a running fake provider. Set User before a sign-in; the next
// authorization signs that user in.
type Provider struct {
	*httptest.Server
	ClientID, Secret string
	Alg              string // RS256 (default) or ES256
	User             User

	mu    sync.Mutex
	rsa   *rsa.PrivateKey
	ec    *ecdsa.PrivateKey
	kid   string
	codes map[string]grant
	// Tamper, if set, changes the claims of issued tokens.
	Tamper func(claims map[string]any)
}

// User is who the provider signs in.
type User struct {
	Subject, Email, Name string
	EmailVerified        *bool
}

type grant struct {
	nonce, challenge, redirect string
	user                       User
}

// New starts a provider on a loopback address.
func New() *Provider { return NewOn("127.0.0.1:0") }

// NewOn starts a provider listening on addr.
func NewOn(addr string) *Provider {
	p := &Provider{ClientID: "maildaemon", Secret: "s3cret", Alg: "RS256", kid: "k1", codes: map[string]grant{}}
	p.rsa, _ = rsa.GenerateKey(rand.Reader, 2048)
	p.ec, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize",
			"token_endpoint": p.URL + "/token", "jwks_uri": p.URL + "/jwks",
			"token_endpoint_auth_methods_supported": []string{"client_secret_basic"}, "code_challenge_methods_supported": []string{"S256"}})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		e := big.NewInt(int64(p.rsa.E)).Bytes()
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
			{"kty": "RSA", "kid": p.kid, "use": "sig", "n": b64(p.rsa.N.Bytes()), "e": b64(e)},
			{"kty": "EC", "kid": p.kid + "-ec", "use": "sig", "crv": "P-256", "x": b64(pad(p.ec.X.Bytes(), 32)), "y": b64(pad(p.ec.Y.Bytes(), 32))},
		}})
	})
	// authorize signs the current user in at once and redirects back.
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("client_id") != p.ClientID || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		code := b64(randBytes(16))
		p.mu.Lock()
		p.codes[code] = grant{nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), redirect: q.Get("redirect_uri"), user: p.User}
		p.mu.Unlock()
		back, _ := url.Parse(q.Get("redirect_uri"))
		bq := back.Query()
		bq.Set("code", code)
		bq.Set("state", q.Get("state"))
		back.RawQuery = bq.Encode()
		http.Redirect(w, r, back.String(), http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		id, secret, _ := r.BasicAuth()
		r.ParseForm()
		p.mu.Lock()
		g, ok := p.codes[r.Form.Get("code")]
		delete(p.codes, r.Form.Get("code"))
		p.mu.Unlock()
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		switch {
		case id != p.ClientID || secret != p.Secret:
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid_client"})
			return
		case !ok || g.redirect != r.Form.Get("redirect_uri") || b64(sum[:]) != g.challenge:
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		claims := map[string]any{"iss": p.URL, "aud": p.ClientID, "sub": g.user.Subject, "nonce": g.nonce,
			"iat": time.Now().Unix(), "exp": time.Now().Add(5 * time.Minute).Unix(), "email": g.user.Email, "name": g.user.Name}
		if g.user.EmailVerified != nil {
			claims["email_verified"] = *g.user.EmailVerified
		}
		json.NewEncoder(w).Encode(map[string]string{"id_token": p.Sign(claims), "token_type": "Bearer"})
	})
	p.Server = httptest.NewUnstartedServer(mux)
	l, err := net.Listen("tcp", addr)
	if err != nil {
		panic(err)
	}
	p.Server.Listener.Close()
	p.Server.Listener = l
	p.Server.Start()
	return p
}

// Sign makes an ID token with the provider's key (after Tamper).
func (p *Provider) Sign(claims map[string]any) string {
	if p.Tamper != nil {
		p.Tamper(claims)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	kid := p.kid
	if p.Alg == "ES256" {
		kid += "-ec"
	}
	h, _ := json.Marshal(map[string]string{"alg": p.Alg, "kid": kid, "typ": "JWT"})
	c, _ := json.Marshal(claims)
	signed := b64(h) + "." + b64(c)
	sum := sha256.Sum256([]byte(signed))
	var sig []byte
	if p.Alg == "ES256" {
		r, s, _ := ecdsa.Sign(rand.Reader, p.ec, sum[:])
		sig = append(pad(r.Bytes(), 32), pad(s.Bytes(), 32)...)
	} else {
		sig, _ = rsa.SignPKCS1v15(rand.Reader, p.rsa, crypto.SHA256, sum[:])
	}
	return signed + "." + b64(sig)
}

// Rotate replaces the signing keys, as providers do from time to time.
func (p *Provider) Rotate() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rsa, _ = rsa.GenerateKey(rand.Reader, 2048)
	p.ec, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p.kid = "k" + strings.TrimLeft(b64(randBytes(3)), "-_")
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func pad(b []byte, n int) []byte {
	if len(b) >= n {
		return b
	}
	return append(make([]byte, n-len(b)), b...)
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}
