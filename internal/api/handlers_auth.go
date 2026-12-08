package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/auth"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

func (s *Server) bootstrap(w http.ResponseWriter, r *http.Request) error {
	var name string
	var sso bool
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		if name, err = s.settings.Str(tx, settings.Platform, "", "instance.name"); err != nil {
			return err
		}
		sso, err = s.ssoAvailable(tx)
		return err
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"setup_required": s.setupRequired(),
		"instance_name":  name,
		"sso":            sso, // some organization offers single sign-on
	})
	return nil
}

func cleanEmail(field, email string) (string, error) {
	email = strings.TrimSpace(email)
	a, err := mail.ParseAddress(email)
	if err != nil || a.Address != email || a.Name != "" || len(email) > 254 {
		return "", badRequest(field, "Enter a valid email address, like name@example.com.")
	}
	return email, nil
}

// platformInt reads an int platform setting. Platform settings are only
// visible in system scope, so this runs its own transaction.
func (s *Server) platformInt(ctx context.Context, key string) (int, error) {
	var n int
	err := s.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		n, err = s.settings.Int(tx, settings.Platform, "", key)
		return err
	})
	return n, err
}

// newPasswordHash validates and hashes a new password.
func (s *Server) newPasswordHash(ctx context.Context, field, password string) (string, error) {
	min, err := s.platformInt(ctx, "auth.min_password_length")
	if err != nil {
		return "", err
	}
	if err := auth.CheckPassword(password, min); err != nil {
		return "", badRequest(field, err.Error())
	}
	return auth.HashPassword(password)
}

// startSession creates a session for u and sets the cookie. It must run in
// system scope or in u's tenant scope.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, tx *store.Tx, u *store.User) error {
	return s.startSessionSSO(w, r, tx, u, false)
}

// startSessionSSO starts a session; sso marks one started through the
// organization's identity provider.
func (s *Server) startSessionSSO(w http.ResponseWriter, r *http.Request, tx *store.Tx, u *store.User, sso bool) error {
	hours, err := s.settings.Int(tx, settings.Platform, "", "auth.session_hours")
	if err != nil {
		return err
	}
	if isApp(r) {
		days, err := s.settings.Int(tx, settings.Platform, "", "auth.app_session_days")
		if err != nil {
			return err
		}
		hours = days * 24
	}
	token, hash, err := auth.NewToken()
	if err != nil {
		return err
	}
	expires := time.Now().Add(time.Duration(hours) * time.Hour)
	ua := r.UserAgent()
	if len(ua) > 300 {
		ua = ua[:300]
	}
	sess := store.Session{UserID: u.ID, TenantID: u.TenantID, IP: clientIP(r), UserAgent: ua, ExpiresAt: expires, SSO: sso}
	if err := tx.CreateSession(&sess, hash); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", Expires: expires, MaxAge: hours * 3600,
		HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteStrictMode,
	})
	return nil
}

// appHeader marks requests from the MailDaemon phone app, whose sign-ins
// last longer (System settings: App session lifetime). Anyone can send it,
// but it only changes how long their own session lasts, within the limit
// the platform administrator sets.
const appHeader = "X-MailDaemon-App"

func isApp(r *http.Request) bool { return r.Header.Get(appHeader) != "" }

func clearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteStrictMode})
}

// ---- setup ----

type setupRequest struct {
	Token        string `json:"token"`
	InstanceName string `json:"instance_name"`
	Name         string `json:"name"`
	Email        string `json:"email"`
	Password     string `json:"password"`
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) error {
	var req setupRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if s.setupToken == "" {
		return conflict("", "Setup is already complete. Sign in instead.")
	}
	ipKey := "setup:" + limitIP(r)
	if !s.limiter.Allow(ipKey) {
		return &problem{Status: http.StatusTooManyRequests, Title: "Too many attempts",
			Detail: "Too many wrong setup tokens. Wait 15 minutes and try again."}
	}
	if !s.checkSetupToken(req.Token) {
		s.limiter.Fail(ipKey)
		return badRequest("token", "The setup token is wrong. Copy it from the server log (docker compose logs app).")
	}

	instance, err := clean("instance_name", "Instance name", req.InstanceName, 1, 60)
	if err != nil {
		return err
	}
	name, err := clean("name", "Name", req.Name, 1, 100)
	if err != nil {
		return err
	}
	email, err := cleanEmail("email", req.Email)
	if err != nil {
		return err
	}

	hash, err := s.newPasswordHash(r.Context(), "password", req.Password)
	if err != nil {
		return err
	}
	err = s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		if n, err := tx.CountUsers(); err != nil {
			return err
		} else if n > 0 {
			return conflict("", "Setup is already complete. Sign in instead.")
		}
		u := store.User{Email: email, Name: name, Role: store.RolePlatformAdmin, PasswordHash: hash}
		if err := tx.CreateUser(&u); err != nil {
			return err
		}
		if _, err := s.settings.Apply(tx, settings.Platform, "",
			map[string]json.RawMessage{"instance.name": mustJSON(instance)}, u.ID); err != nil {
			return err
		}
		if err := s.audit(tx, r, &u, "", "setup.completed", "Created platform administrator "+email); err != nil {
			return err
		}
		return s.startSession(w, r, tx, &u)
	})
	if err != nil {
		return err
	}
	s.setupToken = ""
	s.log.Info("setup completed", "admin", email)
	writeJSON(w, http.StatusCreated, map[string]bool{"ok": true})
	return nil
}

// ---- login / logout ----

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	var req loginRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	ipKey, emailKey := "ip:"+limitIP(r), "email:"+email
	if !s.limiter.Allow(ipKey, emailKey) {
		return &problem{Status: http.StatusTooManyRequests, Title: "Too many attempts",
			Detail: "Too many failed sign-ins. Wait 15 minutes and try again."}
	}
	if len(req.Password) > auth.MaxPasswordLen {
		req.Password = req.Password[:auth.MaxPasswordLen]
	}

	wrong := badRequest("", "The email or password is wrong.")
	var second *store.User // set when a second factor is needed
	err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		u, err := tx.UserByEmail(email)
		if errors.Is(err, store.ErrNotFound) {
			auth.VerifyPassword("", req.Password) // same timing as a real check
			return wrong
		} else if err != nil {
			return err
		}
		if !auth.VerifyPassword(u.PasswordHash, req.Password) {
			return wrong
		}
		if u.Disabled || u.TenantDisabled {
			return forbidden("This account is disabled. Contact your administrator.")
		}
		if sso, err := s.requiresSSO(tx, u); err != nil || sso {
			if err == nil {
				err = errSSORequired
			}
			return err
		}
		if u.HasMFA() {
			second = u
			return nil
		}
		if err := s.audit(tx, r, u, u.TenantID, "auth.login", "With password"); err != nil {
			return err
		}
		return s.startSession(w, r, tx, u)
	})
	if err == wrong {
		// Recorded in its own transaction, because the one above rolled back.
		s.limiter.Fail(ipKey, emailKey)
		_ = s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
			if u, err := tx.UserByEmail(email); err == nil {
				return s.audit(tx, r, u, u.TenantID, "auth.login_failed", "Wrong password")
			}
			return nil
		})
		return wrong
	}
	if err != nil {
		return err
	}
	s.limiter.Reset(emailKey)
	if second != nil {
		return s.startMFA(w, second)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
			return tx.DeleteSessionByToken(auth.HashToken(c.Value))
		}); err != nil {
			return err
		}
	}
	clearCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---- me ----

func (s *Server) me(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	minLen, err := s.platformInt(r.Context(), "auth.min_password_length")
	if err != nil {
		return err
	}
	out := map[string]any{"user": p.User, "min_password_length": minLen,
		"platform_admin": p.platformAdmin(), "mfa_required": p.MFARequired, "mfa_policy": p.MFAPolicy}
	if p.platformAdmin() {
		var list []store.Membership
		if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
			list, err = tx.AdminMemberships(p.Real.ID)
			return err
		}); err != nil {
			return err
		}
		// Only platform administrators see the version: it tells others
		// nothing they need and an attacker which flaws to try.
		out["memberships"], out["context"], out["version"] = list, p.Session.Context, s.version
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

type updateMeRequest struct {
	Name string `json:"name"`
}

func (s *Server) updateMe(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req updateMeRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	name, err := clean("name", "Name", req.Name, 1, 100)
	if err != nil {
		return err
	}
	if err := s.store.Tx(r.Context(), p.selfScope(), func(tx *store.Tx) error {
		return tx.UpdateUserName(p.User.ID, name)
	}); err != nil {
		return err
	}
	p.User.Name, p.Real.Name = name, name
	writeJSON(w, http.StatusOK, map[string]any{"user": p.User})
	return nil
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req changePasswordRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	key := "pw:" + p.User.ID
	if !s.limiter.Allow(key) {
		return &problem{Status: http.StatusTooManyRequests, Title: "Too many attempts",
			Detail: "Too many wrong current passwords. Wait 15 minutes and try again."}
	}
	if !auth.VerifyPassword(p.User.PasswordHash, req.CurrentPassword) {
		s.limiter.Fail(key)
		return badRequest("current_password", "The current password is wrong.")
	}
	if req.NewPassword == req.CurrentPassword {
		return badRequest("new_password", "The new password must differ from the current one.")
	}
	hash, err := s.newPasswordHash(r.Context(), "new_password", req.NewPassword)
	if err != nil {
		return err
	}
	err = s.store.Tx(r.Context(), p.selfScope(), func(tx *store.Tx) error {
		if err := tx.SetPassword(p.User.ID, hash, false); err != nil {
			return err
		}
		if err := tx.DeleteUserSessions(p.User.ID, p.Session.ID); err != nil {
			return err
		}
		return s.audit(tx, r, p.Real, p.Real.TenantID, "user.password_changed", "Changed own password; other sessions signed out")
	})
	if err != nil {
		return err
	}
	s.limiter.Reset(key)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

// ---- sessions ----

type sessionView struct {
	store.Session
	Current bool `json:"current"`
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var list []store.Session
	if err := s.store.Tx(r.Context(), p.selfScope(), func(tx *store.Tx) (err error) {
		list, err = tx.ListSessions(p.User.ID)
		return err
	}); err != nil {
		return err
	}
	out := make([]sessionView, len(list))
	for i, sess := range list {
		out[i] = sessionView{Session: sess, Current: sess.ID == p.Session.ID}
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	id := r.PathValue("id")
	if id == p.Session.ID {
		return badRequest("", "To end this session, sign out instead.")
	}
	err := s.store.Tx(r.Context(), p.selfScope(), func(tx *store.Tx) error {
		return tx.DeleteSession(id, p.User.ID)
	})
	if errors.Is(err, store.ErrNotFound) || isBadUUID(err) {
		return notFound()
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) revokeOtherSessions(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	if err := s.store.Tx(r.Context(), p.selfScope(), func(tx *store.Tx) error {
		return tx.DeleteUserSessions(p.User.ID, p.Session.ID)
	}); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// isBadUUID reports a malformed id in a path, which should read as not found.
func isBadUUID(err error) bool {
	return err != nil && strings.Contains(err.Error(), "invalid input syntax for type uuid")
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
