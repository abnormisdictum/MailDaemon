package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/auth"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

const sessionCookie = "md_session"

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

// clientIP returns the peer address. Proxy headers are not trusted yet.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// principal is the signed-in user of a request.
type principal struct {
	User    *store.User
	Session *store.Session
}

// scope is the database scope the user's own data lives in.
func (p *principal) scope() store.Scope {
	if p.User.Role == store.RolePlatformAdmin {
		return store.SystemScope()
	}
	return store.TenantScope(p.User.TenantID)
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
		p = principal{User: user, Session: sess}
		return tx.TouchSession(sess.ID)
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, errNoSession
	}
	return &p, err
}

// access levels for authed.
const (
	anyUser         = iota
	pendingPassword // also allowed while a password change is required
	tenantAdmin
	platformAdmin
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
		switch {
		case level == tenantAdmin && p.User.Role != store.RoleTenantAdmin,
			level == platformAdmin && p.User.Role != store.RolePlatformAdmin:
			writeProblem(w, forbidden("Your role does not allow this."))
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, p))
		if err := h(w, r); err != nil {
			s.fail(w, r, err)
		}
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
