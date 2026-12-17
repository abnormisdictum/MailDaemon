package api

import (
	"context"
	"errors"
	"github.com/abnormisdictum/maildaemon/internal/events"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/auth"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

const sessionCookie = "md_session"

// hsts is one year; subdomains are not included, as they may belong to others.
const hsts = "max-age=31536000"

// securityHeaders sets strict defaults on every response.
func securityHeaders(next http.Handler) http.Handler {
	const csp = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
		"connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'; object-src 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Cache-Control", "no-store")
		if isHTTPS(r) {
			// Browsers that have seen the site over HTTPS refuse plain HTTP to it.
			h.Set("Strict-Transport-Security", hsts)
		}
		next.ServeHTTP(w, r)
	})
}

// sameOrigin rejects cross-site state-changing requests. Together with
// SameSite=Strict cookies and the JSON-only API this replaces CSRF tokens.
func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			writeProblem(w, forbidden("Cross-site requests are not allowed."))
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			if u, err := url.Parse(origin); err != nil || u.Host != r.Host {
				writeProblem(w, forbidden("Cross-origin requests are not allowed."))
				return
			}
		}
		if r.ContentLength != 0 && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			writeProblem(w, &problem{Status: http.StatusUnsupportedMediaType, Title: "Unsupported media type",
				Detail: "Send the request body as application/json."})
			return
		}
		next.ServeHTTP(w, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

// Unwrap lets http.ResponseController reach the connection, for slow().
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

// logAndRecover logs API requests and turns panics into 500s.
func (s *Server) logAndRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if v := recover(); v != nil {
				s.log.Error("panic", "path", r.URL.Path, "panic", v, "stack", string(debug.Stack()))
				writeProblem(sw, &problem{Status: http.StatusInternalServerError, Title: "Server error"})
			}
			if strings.HasPrefix(r.URL.Path, "/api/") {
				s.log.Info("request", "method", r.Method, "path", r.URL.Path, "status", sw.status,
					"ms", time.Since(start).Milliseconds(), "ip", clientIP(r))
			}
		}()
		next.ServeHTTP(sw, r)
	})
}

// peerIP is the address the connection comes from.
func peerIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// requester is who a request comes from, after trusted proxies.
type requester struct {
	ip    string
	https bool
}

type clientKey struct{}

// clientIP returns the client's address: the peer's, or, for requests from
// a trusted reverse proxy, the one the proxy reports.
func clientIP(r *http.Request) string {
	if c, ok := r.Context().Value(clientKey{}).(requester); ok {
		return c.ip
	}
	return peerIP(r)
}

// isHTTPS reports whether the client reached MailDaemon over HTTPS, directly
// or through a trusted reverse proxy.
func isHTTPS(r *http.Request) bool {
	if c, ok := r.Context().Value(clientKey{}).(requester); ok {
		return c.https
	}
	return r.TLS != nil
}

const proxyCacheTTL = 30 * time.Second

// trustedProxies returns the parsed Trusted reverse proxies setting, read
// at most every 30 seconds (and right after the setting is saved).
func (s *Server) trustedProxies(ctx context.Context) []*net.IPNet {
	s.proxyMu.Lock()
	defer s.proxyMu.Unlock()
	if time.Since(s.proxyLoaded) < proxyCacheTTL {
		return s.proxyNets
	}
	var raw string
	err := s.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		raw, err = s.settings.Str(tx, settings.Platform, "", "network.trusted_proxies")
		return err
	})
	if err != nil {
		s.log.Warn("cannot read the trusted proxies; keeping the previous list", "err", err)
		return s.proxyNets
	}
	nets, err := settings.ParseCIDRs(raw)
	if err != nil {
		s.log.Warn("invalid trusted proxies setting", "err", err)
		nets = nil
	}
	s.proxyNets, s.proxyLoaded = nets, time.Now()
	return nets
}

// forgetTrustedProxies makes the next request read the setting again.
func (s *Server) forgetTrustedProxies() {
	s.proxyMu.Lock()
	s.proxyLoaded = time.Time{}
	s.proxyMu.Unlock()
}

func inNets(ip net.IP, nets []*net.IPNet) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// realClient works out who a request comes from. Only when the connection
// comes from a trusted proxy are X-Forwarded-For and X-Forwarded-Proto
// used. X-Forwarded-For is read from the right: each proxy appends the
// address it received the request from, so the first address that is not a
// trusted proxy is the client. Addresses further left were written by the
// client itself and are ignored.
func (s *Server) realClient(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := requester{ip: peerIP(r), https: r.TLS != nil}
		if peer := net.ParseIP(c.ip); peer != nil {
			if nets := s.trustedProxies(r.Context()); len(nets) > 0 && inNets(peer, nets) {
				var hops []string
				for _, v := range r.Header.Values("X-Forwarded-For") {
					hops = append(hops, strings.Split(v, ",")...)
				}
				for i := len(hops) - 1; i >= 0; i-- {
					ip := net.ParseIP(strings.Trim(strings.TrimSpace(hops[i]), "[]"))
					if ip == nil {
						break
					}
					c.ip = ip.String()
					if !inNets(ip, nets) {
						break
					}
				}
				if protos := r.Header.Values("X-Forwarded-Proto"); len(protos) > 0 {
					list := strings.Split(protos[len(protos)-1], ",")
					c.https = strings.EqualFold(strings.TrimSpace(list[len(list)-1]), "https")
				}
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), clientKey{}, c)))
	})
}

// limitIP is the address that rate limits count against: the peer address,
// or for IPv6 its /64 network, since one host usually holds a whole /64 and
// could otherwise use a new address for every attempt.
func limitIP(r *http.Request) string {
	ip := net.ParseIP(clientIP(r))
	if ip == nil {
		return clientIP(r)
	}
	if v4 := ip.To4(); v4 != nil { // also IPv4 written as IPv6 (::ffff:a.b.c.d)
		return v4.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// principal is the signed-in user of a request.
type principal struct {
	// User is the effective user. For a platform administrator working in an
	// organization they joined, TenantID, TenantName and Role are those of the
	// membership, so every organization-level handler treats them like any
	// other member of that organization.
	User *store.User
	// Real is the account as stored.
	Real    *store.User
	Session *store.Session
	// MFAPolicy says two-factor authentication is required for this user;
	// MFARequired that it is required but not set up yet.
	MFAPolicy, MFARequired bool
}

// platformAdmin reports whether the signed-in account is a platform admin,
// whichever organization they are working in.
func (p *principal) platformAdmin() bool { return p.Real.Role == store.RolePlatformAdmin }

// isAdmin reports an administrator of the organization the user works in, or
// of the whole system.
func (p *principal) isAdmin() bool { return p.platformAdmin() || p.User.Role == store.RoleTenantAdmin }

// scope is the database scope of the organization the user works in.
func (p *principal) scope() store.Scope {
	if p.User.Role == store.RolePlatformAdmin {
		return store.SystemScope()
	}
	return store.TenantScope(p.User.TenantID)
}

// selfScope is the database scope the user's own account row lives in.
func (p *principal) selfScope() store.Scope {
	if p.platformAdmin() {
		return store.SystemScope()
	}
	return store.TenantScope(p.Real.TenantID)
}

type ctxKey struct{}

func current(r *http.Request) *principal { return r.Context().Value(ctxKey{}).(*principal) }

var errNoSession = errors.New("no session")

func (s *Server) loadPrincipal(r *http.Request) (*principal, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil, errNoSession
	}
	var p principal
	err = s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		sess, user, err := tx.SessionByToken(auth.HashToken(c.Value))
		if err != nil {
			return err
		}
		if user.Disabled || user.TenantDisabled {
			return errNoSession
		}
		p = principal{User: user, Real: user, Session: sess}
		if user.Role == store.RolePlatformAdmin && sess.Context != "" {
			if err := s.applyContext(tx, &p); err != nil {
				return err
			}
		}
		if p.MFAPolicy, err = s.mfaPolicy(tx, &p); err != nil {
			return err
		}
		// After single sign-on, two-factor sign-in is the provider's job.
		p.MFARequired = p.MFAPolicy && !user.HasMFA() && !sess.SSO
		return tx.TouchSession(sess.ID)
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNoSession
	}
	return &p, err
}

// applyContext makes a platform administrator a member of the organization
// their session works in, or returns the session to system administration
// if they are no longer a member.
func (s *Server) applyContext(tx *store.Tx, p *principal) error {
	list, err := tx.AdminMemberships(p.Real.ID)
	if err != nil {
		return err
	}
	for _, m := range list {
		if m.TenantID == p.Session.Context && !m.TenantDisabled {
			eff := *p.Real
			eff.TenantID, eff.TenantName, eff.Role = m.TenantID, m.TenantName, m.Role
			p.User = &eff
			return nil
		}
	}
	p.Session.Context = ""
	return tx.SetSessionTenant(p.Session.ID, "")
}

// mfaPolicy reports whether the platform or the user's organization requires
// two-factor authentication for this user. It needs system scope.
func (s *Server) mfaPolicy(tx *store.Tx, p *principal) (bool, error) {
	policy, err := s.settings.Str(tx, settings.Platform, "", "auth.require_mfa")
	if err != nil {
		return false, err
	}
	admin := p.platformAdmin() || p.User.Role == store.RoleTenantAdmin
	if policy == "everyone" || (policy == "admins" && admin) {
		return true, nil
	}
	if p.User.Role == store.RolePlatformAdmin || p.User.TenantID == "" {
		return false, nil
	}
	return s.settings.Bool(tx, settings.Tenant, p.User.TenantID, "auth.require_mfa")
}

// access levels for authed.
const (
	anyUser         = iota
	pendingPassword // also allowed while a password change or two-factor setup is required
	mfaSetup        // also allowed while two-factor setup is required
	tenantAdmin
	platformAdmin
	eitherAdmin // an organization admin, or a platform admin
)

// authed wraps a handler that requires a signed-in user with the given access.
func (s *Server) authed(level int, h func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, err := s.loadPrincipal(r)
		if errors.Is(err, errNoSession) {
			writeProblem(w, &problem{Status: http.StatusUnauthorized, Title: "Not signed in",
				Detail: "Your session has ended. Sign in again.", Code: "unauthenticated"})
			return
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if p.User.MustChangePassword && level != pendingPassword {
			writeProblem(w, &problem{Status: http.StatusForbidden, Title: "Password change required",
				Detail: "Choose a new password before continuing.", Code: "password_change_required"})
			return
		}
		if p.MFARequired && level != pendingPassword && level != mfaSetup {
			writeProblem(w, &problem{Status: http.StatusForbidden, Title: "Two-factor authentication required",
				Detail: "Your administrator requires two-factor authentication. Add an authenticator app or a passkey before continuing.",
				Code:   "mfa_setup_required"})
			return
		}
		switch {
		case level == eitherAdmin && !p.isAdmin():
			writeProblem(w, forbidden("Your role does not allow this."))
			return
		case level == tenantAdmin && p.User.Role != store.RoleTenantAdmin,
			level == platformAdmin && !p.platformAdmin():
			writeProblem(w, forbidden("Your role does not allow this."))
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, p))
		if err := h(w, r); err != nil {
			s.fail(w, r, err)
			return
		}
		if changesMail(r) {
			// Other devices of the user hear that something changed.
			s.hub.Publish(p.User.ID, events.Event{Type: "changed", Origin: p.Session.ID})
		}
	}
}

// changesMail reports whether a successful request changed the user's mail,
// folders, rules or accounts, which clients showing them should reload.
func changesMail(r *http.Request) bool {
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return false
	}
	path := r.URL.Path
	if !strings.HasPrefix(path, "/api/v1/mail/") && !strings.HasPrefix(path, "/api/v1/ai/proposals/") {
		return false
	}
	for _, quiet := range []string{"/test", "/preview", "/oauth/", "/sync"} { // these change nothing, or publish when the sync ends
		if strings.Contains(path, quiet) {
			return false
		}
	}
	return true
}

// slow gives a handler that waits on another server (the AI server, a mail
// server) more time than the HTTP server's default 30-second limits.
func (s *Server) slow(d time.Duration, h func(http.ResponseWriter, *http.Request) error) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		rc := http.NewResponseController(w)
		deadline := time.Now().Add(d)
		if err := rc.SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		if err := rc.SetReadDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		return h(w, r)
	}
}

// handle wraps a public handler that returns an error.
func (s *Server) handle(h func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			s.fail(w, r, err)
		}
	}
}
