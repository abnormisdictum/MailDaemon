package api

// Single sign-on: each organization can connect its own OpenID Connect
// identity provider. Sign-in is the authorization code flow with PKCE:
//
//  1. POST /auth/oidc/start with the user's email finds their organization
//     (by their account, or by the organization's email domains), and
//     returns the provider's sign-in URL. The state is kept on the server,
//     bound to this browser by a cookie.
//  2. The provider sends the browser to GET /auth/oidc/callback with a
//     code, which MailDaemon exchanges for an ID token and verifies.
//  3. The token's subject is linked to a user of that organization: by an
//     earlier link, or by email address (verified by the provider, or in one
//     of the organization's domains), or, if allowed, a new account.

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/oidc"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

const (
	oidcCookie   = "md_oidc"
	oidcPath     = "/api/v1/auth/oidc/"
	callbackPath = "/api/v1/auth/oidc/callback"
	oidcFlowTTL  = 10 * time.Minute
)

// oidcFlow is a sign-in waiting for the provider to send the user back.
type oidcFlow struct {
	tenantID, issuer, clientID, redirect string
	nonce, verifier                      string
	binding                              [32]byte // SHA-256 of the browser's cookie
	// appChallenge, for a sign-in from the phone app: the S256 hash of a
	// secret only the app knows, which it must show to collect the session.
	appChallenge string
	// appRedirect, for the desktop app, is its loopback address
	// (http://127.0.0.1:port/sso) in place of the phone app's maildaemon://sso.
	appRedirect string
}

// ssoHandoff is a finished single sign-on waiting for the phone app.
type ssoHandoff struct {
	userID, challenge string
}

// appRedirect is where the browser goes back to the phone app.
const appRedirect = "maildaemon://sso"

// oidcSettings are an organization's single sign-on settings.
type oidcSettings struct {
	enabled, autoCreate, required bool
	issuer, clientID, secret      string
	domains                       []string
}

func (c oidcSettings) usable() bool { return c.enabled && c.issuer != "" && c.clientID != "" }

func (c oidcSettings) hasDomain(email string) bool {
	at := strings.LastIndexByte(email, '@')
	if at < 0 {
		return false
	}
	for _, d := range c.domains {
		if strings.EqualFold(email[at+1:], d) {
			return true
		}
	}
	return false
}

// oidcConfig reads an organization's settings, the platform's policy and
// whether the platform allows single sign-on at all. It needs system scope.
func (s *Server) oidcConfig(tx *store.Tx, tenantID string) (oidcSettings, oidc.Policy, bool, error) {
	var c oidcSettings
	var pol oidc.Policy
	allowed, err := s.settings.Bool(tx, settings.Platform, "", "auth.allow_org_oidc")
	if err != nil || !allowed {
		return c, pol, false, err
	}
	if pol.AllowPrivate, err = s.settings.Bool(tx, settings.Platform, "", "auth.oidc_allow_private"); err != nil {
		return c, pol, false, err
	}
	pol.AllowLoopback = s.oidcAllowLoopback
	if tenantID == "" {
		return c, pol, true, nil
	}
	v, err := s.settings.Values(tx, settings.Tenant, tenantID)
	if err != nil {
		return c, pol, false, err
	}
	c.enabled, _ = v["oidc.enabled"].(bool)
	c.autoCreate, _ = v["oidc.auto_create"].(bool)
	c.required, _ = v["oidc.required"].(bool)
	c.issuer, _ = v["oidc.issuer"].(string)
	c.clientID, _ = v["oidc.client_id"].(string)
	domains, _ := v["oidc.domains"].(string)
	c.domains, _ = settings.ParseDomains(domains)
	if c.secret, err = s.settings.Secret(tx, settings.Tenant, tenantID, "oidc.client_secret"); err != nil {
		return c, pol, false, err
	}
	return c, pol, true, nil
}

// requiresSSO reports whether a user must sign in through their
// organization's provider: members, when the organization requires it.
// Administrators keep their password, so a broken provider cannot lock the
// organization out.
func (s *Server) requiresSSO(tx *store.Tx, u *store.User) (bool, error) {
	if u.Role != store.RoleUser || u.TenantID == "" {
		return false, nil
	}
	c, _, allowed, err := s.oidcConfig(tx, u.TenantID)
	return allowed && c.usable() && c.required, err
}

var errSSORequired = &problem{Status: http.StatusForbidden, Title: "Single sign-on required", Code: "sso_required",
	Detail: "Your organization signs you in through its identity provider. Use Sign in with single sign-on."}

// ssoAvailable reports whether any organization offers single sign-on, for
// the sign-in page.
func (s *Server) ssoAvailable(tx *store.Tx) (bool, error) {
	if allowed, err := s.settings.Bool(tx, settings.Platform, "", "auth.allow_org_oidc"); err != nil || !allowed {
		return false, err
	}
	on, err := tx.SettingByTenant("oidc.enabled")
	if err != nil {
		return false, err
	}
	for _, v := range on {
		if string(v) == "true" {
			return true, nil
		}
	}
	return false, nil
}

// publicBase is the address users open MailDaemon at.
func (s *Server) publicBase(r *http.Request) (string, error) {
	var public string
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		public, err = s.settings.Str(tx, settings.Platform, "", "instance.public_url")
		return err
	}); err != nil {
		return "", err
	}
	if public != "" {
		return strings.TrimRight(public, "/"), nil
	}
	scheme := "http"
	if isHTTPS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host, nil
}

// checkDomainsFree refuses email domains that another organization uses.
func (s *Server) checkDomainsFree(r *http.Request, tenantID string, raw json.RawMessage) error {
	var v string
	if json.Unmarshal(raw, &v) != nil {
		return nil // the settings validation reports it
	}
	mine, err := settings.ParseDomains(v)
	if err != nil {
		return nil
	}
	var all map[string]json.RawMessage
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		all, err = tx.SettingByTenant("oidc.domains")
		return err
	}); err != nil {
		return err
	}
	for id, other := range all {
		if id == tenantID {
			continue
		}
		var o string
		json.Unmarshal(other, &o)
		list, _ := settings.ParseDomains(o)
		for _, d := range list {
			for _, m := range mine {
				if d == m {
					return badRequest("oidc.domains", fmt.Sprintf("%s is already used by another organization. Ask the platform administrator.", d))
				}
			}
		}
	}
	return nil
}

// ---- sign-in ----

type oidcStartRequest struct {
	Email        string `json:"email"`
	AppChallenge string `json:"app_challenge"` // from the phone app: base64url SHA-256 of its secret
	// AppRedirect, from the desktop app, is where the browser returns:
	// http://127.0.0.1:<port>/sso on this computer. Only loopback is accepted.
	AppRedirect string `json:"app_redirect"`
}

// loopbackRedirect reports whether u is http://127.0.0.1:<port>/sso (or
// [::1]), the only address the desktop app may ask the browser to return to.
func loopbackRedirect(u string) bool {
	p, err := url.Parse(u)
	if err != nil || p.Scheme != "http" || p.Path != "/sso" || p.RawQuery != "" || p.Fragment != "" || p.User != nil {
		return false
	}
	if h := p.Hostname(); h != "127.0.0.1" && h != "::1" {
		return false
	}
	port, err := strconv.Atoi(p.Port())
	return err == nil && port >= 1024 && port <= 65535
}

var errSSOUnavailable = badRequest("email", "Single sign-on is not available for this address. Sign in with your password, or ask your administrator.")

func (s *Server) oidcStart(w http.ResponseWriter, r *http.Request) error {
	var req oidcStartRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	key := "sso:" + limitIP(r)
	if !s.openLimiter.Allow(key) {
		return &problem{Status: http.StatusTooManyRequests, Title: "Too many attempts",
			Detail: "Too many single sign-ins were started. Wait 15 minutes and try again."}
	}
	s.openLimiter.Fail(key) // every start counts: it keeps state
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if len(email) > 254 || !strings.Contains(email, "@") {
		return badRequest("email", "Enter your email address.")
	}
	if c := req.AppChallenge; c != "" {
		if b, err := base64.RawURLEncoding.DecodeString(c); err != nil || len(b) != sha256.Size {
			return badRequest("app_challenge", "Invalid app challenge.")
		}
	}

	if req.AppRedirect != "" && (req.AppChallenge == "" || !loopbackRedirect(req.AppRedirect)) {
		return badRequest("app_redirect", "Invalid app redirect.")
	}
	var cfg oidcSettings
	var pol oidc.Policy
	var tenantID string
	err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		// The organization of an existing user comes first: another
		// organization claiming their domain cannot capture their sign-in.
		u, err := tx.UserByEmail(email)
		switch {
		case err == nil:
			if u.TenantID == "" || u.Disabled || u.TenantDisabled {
				return errSSOUnavailable
			}
			tenantID = u.TenantID
		case errors.Is(err, store.ErrNotFound):
			all, err := tx.SettingByTenant("oidc.domains")
			if err != nil {
				return err
			}
			for id, raw := range all {
				var v string
				json.Unmarshal(raw, &v)
				if (oidcSettings{domains: mustDomains(v)}).hasDomain(email) {
					tenantID = id
					break
				}
			}
			if tenantID == "" {
				return errSSOUnavailable
			}
			t, err := tx.TenantByID(tenantID)
			if err != nil || t.Disabled {
				return errSSOUnavailable
			}
		default:
			return err
		}
		var allowed bool
		if cfg, pol, allowed, err = s.oidcConfig(tx, tenantID); err != nil {
			return err
		}
		if !allowed || !cfg.usable() {
			return errSSOUnavailable
		}
		return nil
	})
	if err != nil {
		return err
	}

	pr, err := s.oidcCache.Discover(r.Context(), cfg.issuer, pol)
	if err != nil {
		s.log.Warn("single sign-on: provider unavailable", "tenant", tenantID, "err", err)
		return &problem{Status: http.StatusBadGateway, Title: "Identity provider unavailable",
			Detail: "Your organization's identity provider cannot be reached right now. Try again later, or ask your administrator."}
	}
	base, err := s.publicBase(r)
	if err != nil {
		return err
	}
	browser := oidc.Random(32)
	flow := oidcFlow{tenantID: tenantID, issuer: cfg.issuer, clientID: cfg.clientID, redirect: base + callbackPath,
		nonce: oidc.Random(24), verifier: oidc.Random(48), binding: sha256.Sum256([]byte(browser)), appChallenge: req.AppChallenge, appRedirect: req.AppRedirect}
	state, err := s.oidcFlows.put(flow, oidcFlowTTL)
	if err != nil {
		return err
	}
	// The phone app signs in through a browser tab, which does not share the
	// app's cookies: there the app's secret binds the sign-in instead.
	if req.AppChallenge == "" {
		// Lax, unlike the session cookie: the provider sends the browser back
		// with a cross-site navigation.
		http.SetCookie(w, &http.Cookie{Name: oidcCookie, Value: browser, Path: oidcPath, MaxAge: int(oidcFlowTTL.Seconds()),
			HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode})
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"redirect_url": pr.AuthCodeURL(cfg.clientID, flow.redirect, state, flow.nonce, flow.verifier, email)})
	return nil
}

func mustDomains(s string) []string {
	list, _ := settings.ParseDomains(s)
	return list
}

// ssoFailure ends a sign-in; code is one of the messages the sign-in page
// knows, so nothing a third party puts in a URL is shown to the user.
type ssoFailure struct {
	code, reason string
}

func (e *ssoFailure) Error() string { return e.reason }

func ssoFail(code, format string, a ...any) error {
	return &ssoFailure{code, fmt.Sprintf(format, a...)}
}

// oidcCallback completes a sign-in. It always answers with a page that
// moves on to MailDaemon: a navigation from MailDaemon's own page, so the
// browser then sends the (SameSite=Strict) session cookie.
func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) error {
	flow, handoff, err := s.completeSSO(w, r)
	tenantID := ""
	if flow != nil {
		tenantID = flow.tenantID
	}
	http.SetCookie(w, &http.Cookie{Name: oidcCookie, Value: "", Path: oidcPath, MaxAge: -1,
		HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode})
	target := "/"
	if err != nil {
		var f *ssoFailure
		if !errors.As(err, &f) {
			s.log.Error("single sign-on failed", "err", err)
			f = &ssoFailure{"failed", "internal error"}
		}
		s.log.Warn("single sign-on refused", "tenant", tenantID, "reason", f.reason, "ip", clientIP(r))
		if tenantID != "" {
			_ = s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
				return s.audit(tx, r, nil, tenantID, "auth.sso_failed", f.reason)
			})
		}
		target = "/login?sso_error=" + url.QueryEscape(f.code)
		handoff = ""
	}
	if flow != nil && flow.appChallenge != "" {
		// Back to the phone app by a redirect: browsers open app links from
		// redirects, not from pages that move on by themselves.
		back := appRedirect
		if flow.appRedirect != "" {
			back = flow.appRedirect
		}
		if handoff != "" {
			target = back + "?code=" + url.QueryEscape(handoff)
		} else {
			target = back + "?error=" + url.QueryEscape(strings.TrimPrefix(target, "/login?sso_error="))
		}
		http.Redirect(w, r, target, http.StatusFound)
		return nil
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	t := html.EscapeString(target)
	_, werr := fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta http-equiv="refresh" content="0;url=%s">`+
		`<title>Signing in…</title></head><body><p><a href="%s">Continue</a></p></body></html>`, t, t)
	return werr
}

// completeSSO checks the provider's answer and signs the user in: in this
// browser, or, for the phone app, by returning a one-time code. It returns
// the flow, when known, for the activity log and the way back.
func (s *Server) completeSSO(w http.ResponseWriter, r *http.Request) (*oidcFlow, string, error) {
	q := r.URL.Query()
	flow, ok := s.oidcFlows.take(q.Get("state"))
	if !ok {
		return nil, "", ssoFail("expired", "unknown or expired state")
	}
	if flow.appChallenge == "" {
		c, err := r.Cookie(oidcCookie)
		if err != nil {
			return &flow, "", ssoFail("expired", "the sign-in was started in another browser (no cookie)")
		}
		if sum := sha256.Sum256([]byte(c.Value)); subtle.ConstantTimeCompare(sum[:], flow.binding[:]) != 1 {
			return &flow, "", ssoFail("expired", "the sign-in was started in another browser (cookie mismatch)")
		}
	}
	if e := q.Get("error"); e != "" {
		code := "failed"
		if e == "access_denied" {
			code = "denied"
		}
		return &flow, "", ssoFail(code, "the provider answered %s: %.200s", e, q.Get("error_description"))
	}

	var cfg oidcSettings
	var pol oidc.Policy
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		var allowed bool
		var err error
		cfg, pol, allowed, err = s.oidcConfig(tx, flow.tenantID)
		if err == nil && (!allowed || !cfg.usable() || cfg.issuer != flow.issuer || cfg.clientID != flow.clientID) {
			return ssoFail("failed", "single sign-on was turned off or changed during the sign-in")
		}
		return err
	}); err != nil {
		return &flow, "", err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	pr, err := s.oidcCache.Discover(ctx, cfg.issuer, pol)
	if err != nil {
		return &flow, "", ssoFail("failed", "%v", err)
	}
	raw, err := pr.Exchange(ctx, cfg.clientID, cfg.secret, flow.redirect, q.Get("code"), flow.verifier)
	if err != nil {
		return &flow, "", ssoFail("failed", "%v", err)
	}
	claims, err := pr.Verify(ctx, raw, cfg.clientID, flow.nonce, time.Now())
	if err != nil {
		return &flow, "", ssoFail("failed", "%v", err)
	}

	var handoff string
	err = s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		u, err := s.ssoUser(tx, r, flow.tenantID, pr.Issuer, cfg, claims)
		if err != nil {
			return err
		}
		if u.Disabled || u.TenantDisabled {
			return ssoFail("disabled", "the account %s is disabled", u.Email)
		}
		if err := s.audit(tx, r, u, u.TenantID, "auth.login", "With single sign-on"); err != nil {
			return err
		}
		if flow.appChallenge != "" {
			var err error
			handoff, err = s.oidcHandoffs.put(ssoHandoff{userID: u.ID, challenge: flow.appChallenge}, 2*time.Minute)
			return err
		}
		return s.startSessionSSO(w, r, tx, u, true)
	})
	return &flow, handoff, err
}

type appExchangeRequest struct {
	Code     string `json:"code"`
	Verifier string `json:"verifier"`
}

// oidcAppExchange gives the phone app its session for a single sign-on
// that finished in a browser tab: the one-time code from the redirect, and
// the secret whose hash the app sent when it started.
func (s *Server) oidcAppExchange(w http.ResponseWriter, r *http.Request) error {
	var req appExchangeRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	key := "sso-app:" + limitIP(r)
	if !s.openLimiter.Allow(key) {
		return &problem{Status: http.StatusTooManyRequests, Title: "Too many attempts", Detail: "Wait 15 minutes and try again."}
	}
	s.openLimiter.Fail(key)
	expired := badRequest("code", "The sign-in has expired. Start it again.")
	h, ok := s.oidcHandoffs.take(req.Code)
	if !ok {
		return expired
	}
	sum := sha256.Sum256([]byte(req.Verifier))
	if subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(h.challenge)) != 1 {
		return expired
	}
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		u, err := tx.UserByID(h.userID)
		if err != nil {
			return err
		}
		if u.Disabled || u.TenantDisabled {
			return forbidden("This account is disabled. Contact your administrator.")
		}
		return s.startSessionSSO(w, r, tx, u, true)
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

// ssoUser finds or creates the user a provider account signs in as.
func (s *Server) ssoUser(tx *store.Tx, r *http.Request, tenantID, issuer string, cfg oidcSettings, c *oidc.Claims) (*store.User, error) {
	u, err := tx.UserByOIDC(tenantID, issuer, c.Subject)
	if err == nil || !errors.Is(err, store.ErrNotFound) {
		return u, err
	}
	// First sign-in: link by email address, which the provider must vouch
	// for: verified, or in a domain the organization says it controls.
	email := strings.ToLower(c.Email)
	if email == "" || len(email) > 254 || !strings.Contains(email, "@") {
		return nil, ssoFail("no_email", "the provider sent no email address for subject %s", c.Subject)
	}
	inDomain := cfg.hasDomain(email)
	if c.EmailVerified != nil && !*c.EmailVerified {
		return nil, ssoFail("unverified", "the provider says %s is not verified", email)
	}
	if !inDomain && c.EmailVerified == nil {
		return nil, ssoFail("unverified", "%s is not in the organization's domains and the provider does not say it is verified", email)
	}
	u, err = tx.UserByEmail(email)
	switch {
	case err == nil:
		if u.TenantID != tenantID {
			return nil, ssoFail("no_account", "%s belongs to another organization or to a platform administrator", email)
		}
	case errors.Is(err, store.ErrNotFound):
		if !cfg.autoCreate || !inDomain {
			return nil, ssoFail("no_account", "%s has no account and is not created automatically", email)
		}
		name := c.Name
		if name == "" {
			name = email[:strings.IndexByte(email, '@')]
		}
		if r := []rune(name); len(r) > 100 {
			name = string(r[:100])
		}
		u = &store.User{TenantID: tenantID, Email: email, Name: name, Role: store.RoleUser}
		if err := tx.CreateUser(u); err != nil {
			return nil, err
		}
		if err := s.audit(tx, r, nil, tenantID, "user.created", email+" (at the first single sign-on)"); err != nil {
			return nil, err
		}
		if u, err = tx.UserByID(u.ID); err != nil {
			return nil, err
		}
	default:
		return nil, err
	}
	if err := tx.LinkOIDC(u.ID, issuer, c.Subject); errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrConflict) {
		return nil, ssoFail("no_account", "%s is already linked to another account at the provider", email)
	} else if err != nil {
		return nil, err
	}
	return u, s.audit(tx, r, u, tenantID, "user.sso_linked", u.Email+" to "+issuer)
}

// ---- organization administration ----

type oidcTestRequest struct {
	Issuer string `json:"issuer"`
}

// oidcInfo returns the redirect URL to register at the provider.
func (s *Server) oidcInfo(w http.ResponseWriter, r *http.Request) error {
	base, err := s.publicBase(r)
	if err != nil {
		return err
	}
	var allowed bool
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		_, _, allowed, err = s.oidcConfig(tx, "")
		return err
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"redirect_url": base + callbackPath, "allowed": allowed})
	return nil
}

// oidcTest checks that an issuer publishes usable OpenID Connect settings.
func (s *Server) oidcTest(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req oidcTestRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	key := "oidctest:" + p.User.ID
	if !s.limiter.Allow(key) {
		return &problem{Status: http.StatusTooManyRequests, Title: "Too many tests", Detail: "Wait a few minutes before testing again."}
	}
	s.limiter.Fail(key)
	var pol oidc.Policy
	var allowed bool
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		_, pol, allowed, err = s.oidcConfig(tx, "")
		return err
	}); err != nil {
		return err
	}
	if !allowed {
		return forbidden("The platform administrator does not allow organizations to use single sign-on.")
	}
	issuer := strings.TrimSpace(req.Issuer)
	if issuer == "" {
		return badRequest("oidc.issuer", "Enter the issuer URL first.")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	s.oidcCache.Forget()
	pr, err := s.oidcCache.Discover(ctx, issuer, pol)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "detail": err.Error()})
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true,
		"detail": "The provider " + pr.Issuer + " answers and publishes its keys. Sign in with single sign-on to check the client ID and secret."})
	return nil
}
