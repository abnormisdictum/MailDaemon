package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/auth"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// OAuth 2.1 authorization server for the MCP server, as the MCP
// specification describes: protected resource metadata (RFC 9728),
// authorization server metadata (RFC 8414), dynamic client registration
// (RFC 7591) for public clients, the authorization code flow with PKCE
// (S256 only), refresh token rotation, and token revocation (RFC 7009).
//
// Clients are not stored: a client id is the client's registration (name
// and redirect URIs), sealed with the server's key, so registering costs
// nothing and cannot fill the database. The user approves each client on a
// consent page of the web app, signed in as usual (with two-factor sign-in
// or single sign-on), and sees the address the client will be sent to.
// Tokens only open the MCP server, read-only.

const (
	oauthScope       = "mail:read"
	oauthCodeTTL     = 2 * time.Minute
	oauthRequestTTL  = 10 * time.Minute
	oauthAccessTTL   = time.Hour
	oauthRefreshTTL  = 30 * 24 * time.Hour
	consentPath      = "/oauth/consent"
	oauthClientAD    = "oauth-client"
	oauthRequestAD   = "oauth-request"
	maxRedirectURIs  = 5
	tokenPrefixToken = "mdp_" // personal access token
	tokenPrefixOAuth = "mda_" // OAuth access token
	tokenPrefixRenew = "mdr_" // OAuth refresh token
)

type oauthClient struct {
	Name     string   `json:"n"`
	Redirect []string `json:"r"`
	Issued   int64    `json:"t"`
}

// oauthRequest is an authorization request waiting for the user's consent.
type oauthRequest struct {
	ClientID  string `json:"c"`
	Name      string `json:"n"`
	Redirect  string `json:"r"`
	Challenge string `json:"p"`
	State     string `json:"s"`
	Resource  string `json:"u"`
	Expires   int64  `json:"e"`
}

// oauthCode is an issued authorization code.
type oauthCode struct {
	userID, tenantID         string
	clientKey, name          string
	redirect, challenge, res string
}

func (s *Server) sealURL(v any, ad string) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	sealed, err := s.settings.Sealer.Seal(string(b), ad)
	if err != nil {
		return "", err
	}
	return strings.NewReplacer("+", "-", "/", "_").Replace(strings.TrimPrefix(sealed, "v1:")), nil
}

func (s *Server) openURL(token, ad string, v any) error {
	if len(token) > 4096 {
		return errors.New("too long")
	}
	plain, err := s.settings.Sealer.Open("v1:"+strings.NewReplacer("-", "+", "_", "/").Replace(token), ad)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(plain), v)
}

func (s *Server) client(clientID string) (*oauthClient, bool) {
	raw, ok := strings.CutPrefix(clientID, "mdc_")
	var c oauthClient
	if !ok || s.openURL(raw, oauthClientAD, &c) != nil {
		return nil, false
	}
	return &c, true
}

func oauthClientKey(clientID string) string {
	h := sha256.Sum256([]byte(clientID))
	return hex.EncodeToString(h[:])
}

func pkceS256(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

// ---- metadata ----

func (s *Server) protectedResourceMetadata(w http.ResponseWriter, r *http.Request) error {
	base, err := s.publicBase(r)
	if err != nil {
		return err
	}
	var name string
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		name, err = s.settings.Str(tx, settings.Platform, "", "instance.name")
		return err
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"resource": base + mcpPath, "authorization_servers": []string{base}, "scopes_supported": []string{oauthScope},
		"bearer_methods_supported": []string{"header"}, "resource_name": strings.TrimSpace(name + " mail"),
	})
	return nil
}

func (s *Server) authServerMetadata(w http.ResponseWriter, r *http.Request) error {
	base, err := s.publicBase(r)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                         base,
		"authorization_endpoint":                         base + "/oauth/authorize",
		"token_endpoint":                                 base + "/oauth/token",
		"registration_endpoint":                          base + "/oauth/register",
		"revocation_endpoint":                            base + "/oauth/revoke",
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"scopes_supported":                               []string{oauthScope},
		"authorization_response_iss_parameter_supported": true,
	})
	return nil
}

// ---- registration ----

var reScheme = regexp.MustCompile(`^[a-z][a-z0-9+.\-]*$`)

// checkRedirect accepts https addresses, http only on this computer
// (loopback, for desktop apps), and private-use schemes of native apps
// (RFC 8252), such as cursor://.
func checkRedirect(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Fragment != "" || len(raw) > 2000 || u.User != nil {
		return errors.New("each redirect URI must be an absolute URL without a fragment")
	}
	switch u.Scheme {
	case "https":
		if u.Host == "" {
			return errors.New("https redirect URIs need a host")
		}
	case "http":
		host := u.Hostname()
		if ip := net.ParseIP(host); !(host == "localhost" || ip != nil && ip.IsLoopback()) {
			return errors.New("http redirect URIs are allowed only for localhost")
		}
	case "javascript", "data", "file", "vbscript", "blob", "about", "ftp", "ws", "wss", "mailto", "tel":
		return errors.New("this redirect URI scheme is not allowed")
	default:
		if !reScheme.MatchString(u.Scheme) {
			return errors.New("invalid redirect URI scheme")
		}
	}
	return nil
}

func oauthError(w http.ResponseWriter, status int, code, desc string) {
	writeJSON(w, status, map[string]string{"error": code, "error_description": desc})
}

func (s *Server) oauthRegister(w http.ResponseWriter, r *http.Request) error {
	if key := "oauth-register:" + limitIP(r); !s.openLimiter.Allow(key) {
		oauthError(w, http.StatusTooManyRequests, "slow_down", "Too many registrations. Try again later.")
		return nil
	} else {
		s.openLimiter.Fail(key)
	}
	var req struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
		GrantTypes   []string `json:"grant_types"`
		ResponseType []string `json:"response_types"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "The registration must be a JSON object.")
		return nil
	}
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > maxRedirectURIs {
		oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", "Give one to five redirect_uris.")
		return nil
	}
	for _, u := range req.RedirectURIs {
		if err := checkRedirect(u); err != nil {
			oauthError(w, http.StatusBadRequest, "invalid_redirect_uri", err.Error())
			return nil
		}
	}
	for _, g := range req.GrantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			oauthError(w, http.StatusBadRequest, "invalid_client_metadata", "Only the authorization_code and refresh_token grants are supported.")
			return nil
		}
	}
	name := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, req.ClientName))
	if name == "" {
		name = "AI client"
	}
	if len([]rune(name)) > 80 {
		name = string([]rune(name)[:80])
	}
	now := time.Now().Unix()
	sealed, err := s.sealURL(oauthClient{Name: name, Redirect: req.RedirectURIs, Issued: now}, oauthClientAD)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id": "mdc_" + sealed, "client_id_issued_at": now, "client_name": name, "redirect_uris": req.RedirectURIs,
		"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"},
		"token_endpoint_auth_method": "none", "scope": oauthScope,
	})
	return nil
}

// ---- authorization ----

func redirectWith(redirect string, params url.Values) string {
	u, _ := url.Parse(redirect)
	q := u.Query()
	for k, v := range params {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (s *Server) oauthAuthorize(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	fail := func(msg string) error {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("This sign-in request is not valid: " + msg + "\nClose this page and connect the AI client again.\n"))
		return nil
	}
	clientID, redirect := q.Get("client_id"), q.Get("redirect_uri")
	c, ok := s.client(clientID)
	if !ok {
		return fail("the client is not registered with this server.")
	}
	if redirect == "" && len(c.Redirect) == 1 {
		redirect = c.Redirect[0]
	}
	if !contains(c.Redirect, redirect) {
		return fail("the redirect address is not one the client registered.")
	}
	base, err := s.publicBase(r)
	if err != nil {
		return err
	}
	back := func(code, desc string) error {
		v := url.Values{"error": {code}, "error_description": {desc}, "iss": {base}}
		if st := q.Get("state"); st != "" {
			v.Set("state", st)
		}
		http.Redirect(w, r, redirectWith(redirect, v), http.StatusFound)
		return nil
	}
	if q.Get("response_type") != "code" {
		return back("unsupported_response_type", "Only response_type=code is supported.")
	}
	if q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43 {
		return back("invalid_request", "PKCE with code_challenge_method=S256 is required.")
	}
	if sc := q.Get("scope"); sc != "" {
		for _, x := range strings.Fields(sc) {
			if x != oauthScope {
				return back("invalid_scope", "The only scope is "+oauthScope+".")
			}
		}
	}
	res := q.Get("resource")
	if res != "" && strings.TrimRight(res, "/") != base+mcpPath {
		return back("invalid_target", "The resource must be "+base+mcpPath+".")
	}
	if len(q.Get("state")) > 1000 {
		return back("invalid_request", "The state is too long.")
	}
	sealed, err := s.sealURL(oauthRequest{ClientID: clientID, Name: c.Name, Redirect: redirect, Challenge: q.Get("code_challenge"),
		State: q.Get("state"), Resource: res, Expires: time.Now().Add(oauthRequestTTL).Unix()}, oauthRequestAD)
	if err != nil {
		return err
	}
	http.Redirect(w, r, consentPath+"?request="+url.QueryEscape(sealed), http.StatusFound)
	return nil
}

func (s *Server) consentRequest(raw string) (*oauthRequest, error) {
	var req oauthRequest
	if s.openURL(raw, oauthRequestAD, &req) != nil {
		return nil, badRequest("request", "This sign-in request is not valid. Connect the AI client again.")
	}
	if time.Now().Unix() > req.Expires {
		return nil, badRequest("request", "This sign-in request has expired. Connect the AI client again.")
	}
	return &req, nil
}

// describeConsent tells the consent page what is asked.
func (s *Server) describeConsent(w http.ResponseWriter, r *http.Request) error {
	req, err := s.consentRequest(r.URL.Query().Get("request"))
	if err != nil {
		return err
	}
	p := current(r)
	var reason string
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		reason, err = s.mcpAvailable(tx, p.User.TenantID)
		return err
	}); err != nil {
		return err
	}
	u, _ := url.Parse(req.Redirect)
	host := u.Host
	if host == "" {
		host = u.Scheme + ":"
	}
	writeJSON(w, http.StatusOK, map[string]any{"client_name": req.Name, "redirect_uri": req.Redirect, "redirect_host": host,
		"available": reason == "", "reason": reason, "user": p.User.Email, "organization": p.User.TenantName})
	return nil
}

func (s *Server) consent(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Request string `json:"request"`
		Allow   bool   `json:"allow"`
	}
	if err := decode(w, r, &body); err != nil {
		return err
	}
	req, err := s.consentRequest(body.Request)
	if err != nil {
		return err
	}
	p := current(r)
	base, err := s.publicBase(r)
	if err != nil {
		return err
	}
	v := url.Values{"iss": {base}}
	if req.State != "" {
		v.Set("state", req.State)
	}
	if !body.Allow {
		v.Set("error", "access_denied")
		v.Set("error_description", "The user did not allow access.")
		writeJSON(w, http.StatusOK, map[string]string{"redirect": redirectWith(req.Redirect, v)})
		return nil
	}
	var reason string
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		reason, err = s.mcpAvailable(tx, p.User.TenantID)
		return err
	}); err != nil {
		return err
	}
	if reason != "" {
		return forbidden(reason)
	}
	code, err := s.oauthCodes.put(oauthCode{userID: p.User.ID, tenantID: p.User.TenantID, clientKey: oauthClientKey(req.ClientID), name: req.Name,
		redirect: req.Redirect, challenge: req.Challenge, res: req.Resource}, oauthCodeTTL)
	if err != nil {
		return err
	}
	v.Set("code", code)
	writeJSON(w, http.StatusOK, map[string]string{"redirect": redirectWith(req.Redirect, v)})
	return nil
}

// ---- tokens ----

func newPrefixedToken(prefix string) (string, []byte, error) {
	t, _, err := auth.NewToken()
	if err != nil {
		return "", nil, err
	}
	t = prefix + t
	return t, auth.HashToken(t), nil
}

func (s *Server) oauthToken(w http.ResponseWriter, r *http.Request) error {
	key := "oauth-token:" + limitIP(r)
	if !s.limiter.Allow(key) {
		oauthError(w, http.StatusTooManyRequests, "slow_down", "Too many failed attempts. Try again later.")
		return nil
	}
	bad := func(code, desc string) error {
		s.limiter.Fail(key)
		oauthError(w, http.StatusBadRequest, code, desc)
		return nil
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") || r.ParseForm() != nil {
		return bad("invalid_request", "Send the request as application/x-www-form-urlencoded.")
	}
	f := r.PostForm
	clientID := f.Get("client_id")
	if _, ok := s.client(clientID); !ok {
		s.limiter.Fail(key)
		oauthError(w, http.StatusUnauthorized, "invalid_client", "Unknown client.")
		return nil
	}
	base, err := s.publicBase(r)
	if err != nil {
		return err
	}
	if res := f.Get("resource"); res != "" && strings.TrimRight(res, "/") != base+mcpPath {
		return bad("invalid_target", "The resource must be "+base+mcpPath+".")
	}
	now := time.Now()
	access, accessHash, err := newPrefixedToken(tokenPrefixOAuth)
	if err != nil {
		return err
	}
	refresh, refreshHash, err := newPrefixedToken(tokenPrefixRenew)
	if err != nil {
		return err
	}
	refreshExp := now.Add(oauthRefreshTTL)

	switch f.Get("grant_type") {
	case "authorization_code":
		c, ok := s.oauthCodes.take(f.Get("code"))
		if !ok {
			return bad("invalid_grant", "The authorization code is not valid or has expired.")
		}
		if c.clientKey != oauthClientKey(clientID) || c.redirect != f.Get("redirect_uri") && f.Get("redirect_uri") != "" {
			return bad("invalid_grant", "The code was issued to another client or redirect URI.")
		}
		if subtle.ConstantTimeCompare([]byte(pkceS256(f.Get("code_verifier"))), []byte(c.challenge)) != 1 {
			return bad("invalid_grant", "The code verifier does not match.")
		}
		g := store.MCPGrant{TenantID: c.tenantID, UserID: c.userID, Kind: "oauth", Name: c.name, ClientKey: c.clientKey,
			RedirectURI: c.redirect, AccessHash: accessHash, AccessExpires: now.Add(oauthAccessTTL), RefreshHash: refreshHash, RefreshExpires: &refreshExp}
		var reason string
		var u *store.User
		err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
			if reason, err = s.mcpAvailable(tx, c.tenantID); err != nil || reason != "" {
				return err
			}
			if u, err = tx.UserByID(c.userID); err != nil {
				return err
			}
			if u.Disabled {
				reason = "This account is disabled."
			}
			return tx.PurgeMCPGrants()
		})
		if err != nil {
			return err
		}
		if reason != "" {
			return bad("access_denied", reason)
		}
		if err := s.store.Tx(r.Context(), store.UserScope(c.tenantID, c.userID), func(tx *store.Tx) error {
			return tx.CreateMCPGrant(&g)
		}); err != nil {
			return err
		}
		if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
			return s.audit(tx, r, u, c.tenantID, "mcp.oauth_granted", g.Name)
		}); err != nil {
			return err
		}
	case "refresh_token":
		hash := auth.HashToken(f.Get("refresh_token"))
		var g *store.MCPGrant
		var reused bool
		err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
			g, err = tx.MCPGrantByRefresh(hash)
			if errors.Is(err, store.ErrNotFound) {
				old, err := tx.RevokeReusedRefresh(hash)
				if err == nil {
					reused = true
					u, _ := tx.UserByID(old.UserID)
					return s.audit(tx, r, u, old.TenantID, "mcp.oauth_revoked", old.Name+": a refresh token was used twice")
				}
				if errors.Is(err, store.ErrNotFound) {
					return nil
				}
				return err
			}
			if err != nil || g.ClientKey != oauthClientKey(clientID) {
				g = nil
				return err
			}
			return tx.RotateMCPGrant(g.ID, accessHash, now.Add(oauthAccessTTL), refreshHash, refreshExp)
		})
		if err != nil {
			return err
		}
		if reused {
			return bad("invalid_grant", "This refresh token was already used, so the authorization was revoked. Connect again.")
		}
		if g == nil {
			return bad("invalid_grant", "The refresh token is not valid or has expired.")
		}
	default:
		return bad("unsupported_grant_type", "Use authorization_code or refresh_token.")
	}
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(oauthAccessTTL.Seconds()),
		"refresh_token": refresh, "scope": oauthScope})
	return nil
}

// oauthRevoke ends the authorization a token belongs to (RFC 7009). It
// answers 200 whether or not the token was valid.
func (s *Server) oauthRevoke(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if r.ParseForm() != nil || r.PostForm.Get("token") == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request", "Send the token as a form field.")
		return nil
	}
	err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		g, err := tx.RevokeMCPToken(auth.HashToken(r.PostForm.Get("token")))
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		u, _ := tx.UserByID(g.UserID)
		return s.audit(tx, r, u, g.TenantID, "mcp.oauth_revoked", g.Name)
	})
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusOK)
	return nil
}

// ---- routing ----

// tokenRoutes serves the MCP and OAuth endpoints that clients reach from
// anywhere with bearer tokens or public client ids, never with cookies:
// they allow any origin (CORS) and skip the same-origin check.
func (s *Server) tokenRoutes(next http.Handler) http.Handler {
	routes := map[string]func(http.ResponseWriter, *http.Request){
		mcpPath:                                 s.mcp,
		"/.well-known/oauth-protected-resource": s.handle(s.protectedResourceMetadata),
		"/.well-known/oauth-protected-resource" + mcpPath: s.handle(s.protectedResourceMetadata),
		"/.well-known/oauth-authorization-server":         s.handle(s.authServerMetadata),
		"/oauth/register": s.postOnly(s.handle(s.oauthRegister)),
		"/oauth/token":    s.postOnly(s.handle(s.oauthToken)),
		"/oauth/revoke":   s.postOnly(s.handle(s.oauthRevoke)),
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, ok := routes[strings.TrimRight(r.URL.Path, "/")]
		if !ok || r.URL.Path == "/" {
			next.ServeHTTP(w, r)
			return
		}
		hd := w.Header()
		hd.Set("Access-Control-Allow-Origin", "*")
		hd.Set("Access-Control-Expose-Headers", "WWW-Authenticate, Mcp-Session-Id, MCP-Protocol-Version")
		if r.Method == http.MethodOptions {
			hd.Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			hd.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, MCP-Protocol-Version, Mcp-Session-Id, Last-Event-ID")
			hd.Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h(w, r)
	})
}

func (s *Server) postOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "Use POST.")
			return
		}
		h(w, r)
	}
}
