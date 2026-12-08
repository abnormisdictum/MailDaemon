// Package oidc signs users in with an OpenID Connect provider: the
// authorization code flow with PKCE, a state and a nonce, and ID tokens
// verified against the provider's published keys. It uses only the
// standard library.
package oidc

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	_ "crypto/sha512" // SHA-384 and SHA-512 for RS/PS/ES 384 and 512
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Error is a problem with the provider or a sign-in; its text is for
// administrators.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func fail(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...)} }

// Policy says which provider addresses may be reached.
type Policy struct {
	AllowPrivate  bool // private networks, and plain http:// there
	AllowLoopback bool // tests only
}

func (p Policy) checkIP(ip net.IP) error {
	switch {
	case ip.IsLoopback() && p.AllowLoopback:
		return nil
	case ip.IsLoopback(), ip.IsUnspecified(), ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(),
		ip.IsMulticast(), ip.IsInterfaceLocalMulticast():
		return fmt.Errorf("address %s is not allowed", ip)
	case (ip.IsPrivate() || cgnat.Contains(ip)) && !p.AllowPrivate:
		return fmt.Errorf("address %s is on a private network; a platform administrator can allow identity providers on private networks", ip)
	}
	return nil
}

var cgnat = &net.IPNet{IP: net.IP{100, 64, 0, 0}, Mask: net.CIDRMask(10, 32)}

// checkURL requires https://, or http:// when private networks are allowed.
func (p Policy) checkURL(raw, what string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fail("The provider's %s is not a valid URL.", what)
	}
	if u.Scheme == "http" && !p.AllowPrivate && !p.AllowLoopback {
		return nil, fail("The provider's %s must use https://.", what)
	}
	return u, nil
}

// Client returns an HTTP client that only connects where the policy allows,
// checked on the resolved address of every connection (redirects too).
func (p Policy) Client() *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip := net.ParseIP(host)
		if ip == nil {
			return fmt.Errorf("bad address %s", host)
		}
		return p.checkIP(ip)
	}}
	return &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{Proxy: nil, DialContext: dialer.DialContext, ForceAttemptHTTP2: true,
			TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 10 * time.Second, MaxIdleConns: 10},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			_, err := p.checkURL(req.URL.String(), "redirect")
			return err
		},
	}
}

const maxBody = 1 << 20

func getJSON(ctx context.Context, hc *http.Client, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return fail("Cannot reach the provider: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fail("The provider answered %s for %s.", resp.Status, u)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(v); err != nil {
		return fail("The provider's answer from %s is not valid JSON.", u)
	}
	return nil
}

// ---- provider metadata and keys ----

// Provider is a discovered OpenID Connect provider.
type Provider struct {
	Issuer        string
	AuthURL       string
	TokenURL      string
	JWKSURL       string
	tokenAuthPost bool // the provider takes the client secret in the form, not Basic

	policy Policy
	hc     *http.Client

	mu        sync.Mutex
	keys      map[string]crypto.PublicKey // by key id ("" for keys without one)
	keysAt    time.Time
	fetchedAt time.Time
}

// Cache keeps discovered providers for an hour, so a sign-in does not
// fetch the provider's metadata and keys every time.
type Cache struct {
	mu sync.Mutex
	m  map[string]*Provider
}

const metadataTTL = time.Hour

// Discover returns the provider for an issuer, from the cache or from
// <issuer>/.well-known/openid-configuration.
func (c *Cache) Discover(ctx context.Context, issuer string, p Policy) (*Provider, error) {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	key := fmt.Sprintf("%s|%v|%v", issuer, p.AllowPrivate, p.AllowLoopback)
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]*Provider{}
	}
	if pr, ok := c.m[key]; ok && time.Since(pr.fetchedAt) < metadataTTL {
		c.mu.Unlock()
		return pr, nil
	}
	c.mu.Unlock()
	pr, err := discover(ctx, issuer, p)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	if len(c.m) > 1000 {
		c.m = map[string]*Provider{}
	}
	c.m[key] = pr
	c.mu.Unlock()
	return pr, nil
}

// Forget drops a cached provider, after its settings changed.
func (c *Cache) Forget() {
	c.mu.Lock()
	c.m = nil
	c.mu.Unlock()
}

func discover(ctx context.Context, issuer string, p Policy) (*Provider, error) {
	if _, err := p.checkURL(issuer, "issuer URL"); err != nil {
		return nil, err
	}
	hc := p.Client()
	var meta struct {
		Issuer        string   `json:"issuer"`
		Authorization string   `json:"authorization_endpoint"`
		Token         string   `json:"token_endpoint"`
		JWKS          string   `json:"jwks_uri"`
		AuthMethods   []string `json:"token_endpoint_auth_methods_supported"`
		Codes         []string `json:"code_challenge_methods_supported"`
	}
	if err := getJSON(ctx, hc, issuer+"/.well-known/openid-configuration", &meta); err != nil {
		return nil, err
	}
	// The issuer must be the one configured (a trailing slash aside), so one
	// provider cannot speak for another.
	if strings.TrimRight(meta.Issuer, "/") != issuer {
		return nil, fail("The provider calls itself %q, not %q. Enter its issuer exactly.", meta.Issuer, issuer)
	}
	pr := &Provider{Issuer: meta.Issuer, AuthURL: meta.Authorization, TokenURL: meta.Token, JWKSURL: meta.JWKS,
		policy: p, hc: hc, fetchedAt: time.Now()}
	for what, u := range map[string]string{"authorization endpoint": pr.AuthURL, "token endpoint": pr.TokenURL, "key set (jwks_uri)": pr.JWKSURL} {
		if u == "" {
			return nil, fail("The provider publishes no %s.", what)
		}
		if _, err := p.checkURL(u, what); err != nil {
			return nil, err
		}
	}
	if len(meta.AuthMethods) > 0 && !contains(meta.AuthMethods, "client_secret_basic") {
		if !contains(meta.AuthMethods, "client_secret_post") {
			return nil, fail("The provider supports neither client_secret_basic nor client_secret_post for the client secret.")
		}
		pr.tokenAuthPost = true
	}
	if len(meta.Codes) > 0 && !contains(meta.Codes, "S256") {
		return nil, fail("The provider does not support PKCE with S256.")
	}
	if err := pr.loadKeys(ctx); err != nil {
		return nil, err
	}
	return pr, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func b64(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

func (k jwk) publicKey() (crypto.PublicKey, error) {
	switch k.Kty {
	case "RSA":
		n, err1 := b64(k.N)
		e, err2 := b64(k.E)
		if err1 != nil || err2 != nil || len(e) == 0 || len(e) > 4 {
			return nil, errors.New("bad RSA key")
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
		if pub.N.BitLen() < 2048 {
			return nil, errors.New("RSA key shorter than 2048 bits")
		}
		return pub, nil
	case "EC":
		var curve elliptic.Curve
		switch k.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		case "P-521":
			curve = elliptic.P521()
		default:
			return nil, errors.New("unsupported curve")
		}
		x, err1 := b64(k.X)
		y, err2 := b64(k.Y)
		if err1 != nil || err2 != nil {
			return nil, errors.New("bad EC key")
		}
		pub := &ecdsa.PublicKey{Curve: curve, X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
		if !curve.IsOnCurve(pub.X, pub.Y) {
			return nil, errors.New("EC point not on curve")
		}
		return pub, nil
	}
	return nil, errors.New("unsupported key type")
}

func (pr *Provider) loadKeys(ctx context.Context) error {
	var set struct {
		Keys []jwk `json:"keys"`
	}
	if err := getJSON(ctx, pr.hc, pr.JWKSURL, &set); err != nil {
		return err
	}
	keys := map[string]crypto.PublicKey{}
	for _, k := range set.Keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		if pub, err := k.publicKey(); err == nil {
			keys[k.Kid] = pub
		}
	}
	if len(keys) == 0 {
		return fail("The provider's key set has no usable signing keys.")
	}
	pr.mu.Lock()
	pr.keys, pr.keysAt = keys, time.Now()
	pr.mu.Unlock()
	return nil
}

// key finds the key for a token; an unknown key id reloads the key set (at
// most once a minute), since providers rotate their keys.
func (pr *Provider) key(ctx context.Context, kid string) (crypto.PublicKey, error) {
	lookup := func() crypto.PublicKey {
		pr.mu.Lock()
		defer pr.mu.Unlock()
		if k, ok := pr.keys[kid]; ok {
			return k
		}
		if kid == "" && len(pr.keys) == 1 {
			for _, k := range pr.keys {
				return k
			}
		}
		return nil
	}
	if k := lookup(); k != nil {
		return k, nil
	}
	pr.mu.Lock()
	recent := time.Since(pr.keysAt) < time.Minute
	pr.mu.Unlock()
	if !recent {
		if err := pr.loadKeys(ctx); err != nil {
			return nil, err
		}
		if k := lookup(); k != nil {
			return k, nil
		}
	}
	return nil, fail("The ID token is signed with a key the provider does not publish.")
}

// ---- the sign-in flow ----

// Random returns a random URL-safe string of n bytes.
func Random(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// Challenge is the PKCE S256 challenge for a verifier.
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// AuthCodeURL is where to send the browser to sign in.
func (pr *Provider) AuthCodeURL(clientID, redirect, state, nonce, verifier, loginHint string) string {
	q := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {redirect},
		"scope": {"openid email profile"}, "state": {state}, "nonce": {nonce},
		"code_challenge": {Challenge(verifier)}, "code_challenge_method": {"S256"}}
	if loginHint != "" {
		q.Set("login_hint", loginHint)
	}
	sep := "?"
	if strings.Contains(pr.AuthURL, "?") {
		sep = "&"
	}
	return pr.AuthURL + sep + q.Encode()
}

// Exchange trades an authorization code for the ID token.
func (pr *Provider) Exchange(ctx context.Context, clientID, secret, redirect, code, verifier string) (string, error) {
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect},
		"code_verifier": {verifier}}
	if pr.tokenAuthPost {
		form.Set("client_id", clientID)
		form.Set("client_secret", secret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, pr.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if !pr.tokenAuthPost {
		req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(secret)) // RFC 6749 2.3.1
	}
	resp, err := pr.hc.Do(req)
	if err != nil {
		return "", fail("Cannot reach the provider's token endpoint: %v", err)
	}
	defer resp.Body.Close()
	var out struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
		Desc    string `json:"error_description"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&out); err != nil {
		return "", fail("The provider's token endpoint answered %s without valid JSON.", resp.Status)
	}
	if resp.StatusCode != http.StatusOK || out.Error != "" {
		return "", fail("The provider refused the sign-in: %s %s", out.Error, out.Desc)
	}
	if out.IDToken == "" {
		return "", fail("The provider returned no ID token.")
	}
	return out.IDToken, nil
}

// Claims are what MailDaemon uses from an ID token.
type Claims struct {
	Subject       string
	Email         string
	EmailVerified *bool // nil when the provider does not say
	Name          string
}

const leeway = 2 * time.Minute

// Verify checks an ID token's signature, issuer, audience, times and nonce,
// and returns its claims.
func (pr *Provider) Verify(ctx context.Context, raw, clientID, nonce string, now time.Time) (*Claims, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, fail("The ID token is malformed.")
	}
	hb, err1 := b64(parts[0])
	pb, err2 := b64(parts[1])
	sig, err3 := b64(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return nil, fail("The ID token is malformed.")
	}
	var head struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(hb, &head); err != nil {
		return nil, fail("The ID token is malformed.")
	}
	key, err := pr.key(ctx, head.Kid)
	if err != nil {
		return nil, err
	}
	if err := verifySignature(head.Alg, key, []byte(parts[0]+"."+parts[1]), sig); err != nil {
		return nil, err
	}

	var c struct {
		Iss           string          `json:"iss"`
		Sub           string          `json:"sub"`
		Aud           json.RawMessage `json:"aud"`
		Azp           string          `json:"azp"`
		Exp           json.Number     `json:"exp"`
		Iat           json.Number     `json:"iat"`
		Nbf           json.Number     `json:"nbf"`
		Nonce         string          `json:"nonce"`
		Email         string          `json:"email"`
		EmailVerified any             `json:"email_verified"`
		Name          string          `json:"name"`
		Preferred     string          `json:"preferred_username"`
	}
	dec := json.NewDecoder(strings.NewReader(string(pb)))
	dec.UseNumber()
	if err := dec.Decode(&c); err != nil {
		return nil, fail("The ID token's claims are malformed.")
	}
	if c.Iss != pr.Issuer {
		return nil, fail("The ID token comes from %q, not from %q.", c.Iss, pr.Issuer)
	}
	var aud []string
	if err := json.Unmarshal(c.Aud, &aud); err != nil {
		var one string
		if json.Unmarshal(c.Aud, &one) != nil {
			return nil, fail("The ID token has no audience.")
		}
		aud = []string{one}
	}
	if !contains(aud, clientID) || (len(aud) > 1 && c.Azp != clientID) || (c.Azp != "" && c.Azp != clientID) {
		return nil, fail("The ID token was issued for another application.")
	}
	at := func(n json.Number) (time.Time, bool) {
		f, err := n.Float64()
		if err != nil || n == "" {
			return time.Time{}, false
		}
		return time.Unix(int64(f), 0), true
	}
	exp, ok := at(c.Exp)
	if !ok || now.After(exp.Add(leeway)) {
		return nil, fail("The ID token has expired. Check the server's clock.")
	}
	if iat, ok := at(c.Iat); ok && iat.After(now.Add(leeway)) {
		return nil, fail("The ID token was issued in the future. Check the server's clock.")
	}
	if nbf, ok := at(c.Nbf); ok && nbf.After(now.Add(leeway)) {
		return nil, fail("The ID token is not valid yet. Check the server's clock.")
	}
	if c.Nonce == "" || c.Nonce != nonce {
		return nil, fail("The ID token does not belong to this sign-in (nonce mismatch).")
	}
	if c.Sub == "" || len(c.Sub) > 255 {
		return nil, fail("The ID token has no valid subject.")
	}
	out := &Claims{Subject: c.Sub, Email: strings.TrimSpace(c.Email), Name: strings.TrimSpace(c.Name)}
	switch v := c.EmailVerified.(type) {
	case bool:
		out.EmailVerified = &v
	case string: // some providers send "true"
		b := strings.EqualFold(v, "true")
		out.EmailVerified = &b
	}
	if out.Name == "" {
		out.Name = strings.TrimSpace(c.Preferred)
	}
	return out, nil
}

func verifySignature(alg string, key crypto.PublicKey, signed, sig []byte) error {
	var h crypto.Hash
	switch alg[min(2, len(alg)):] {
	case "256":
		h = crypto.SHA256
	case "384":
		h = crypto.SHA384
	case "512":
		h = crypto.SHA512
	default:
		return fail("The ID token uses the algorithm %q, which is not allowed.", alg)
	}
	hasher := h.New()
	hasher.Write(signed)
	digest := hasher.Sum(nil)
	bad := fail("The ID token's signature is not valid.")
	switch {
	case strings.HasPrefix(alg, "RS"), strings.HasPrefix(alg, "PS"):
		pub, ok := key.(*rsa.PublicKey)
		if !ok {
			return bad
		}
		var err error
		if alg[0] == 'R' {
			err = rsa.VerifyPKCS1v15(pub, h, digest, sig)
		} else {
			err = rsa.VerifyPSS(pub, h, digest, sig, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
		}
		if err != nil {
			return bad
		}
	case strings.HasPrefix(alg, "ES"):
		pub, ok := key.(*ecdsa.PublicKey)
		if !ok {
			return bad
		}
		size := (pub.Curve.Params().BitSize + 7) / 8
		if want := map[string]int{"ES256": 32, "ES384": 48, "ES512": 66}[alg]; want != size || len(sig) != 2*size {
			return bad
		}
		r, s := new(big.Int).SetBytes(sig[:size]), new(big.Int).SetBytes(sig[size:])
		if !ecdsa.Verify(pub, digest, r, s) {
			return bad
		}
	default:
		return fail("The ID token uses the algorithm %q, which is not allowed.", alg)
	}
	return nil
}
