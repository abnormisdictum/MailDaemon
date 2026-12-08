package api

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/auth"
	"github.com/abnormisdictum/maildaemon/internal/mfa"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
	"github.com/abnormisdictum/maildaemon/internal/webauthn"
)

// Two-factor authentication (authenticator apps, recovery codes, passkeys)
// and platform administrators' organization memberships.

// ttlStore keeps short-lived values (sign-in steps, passkey challenges) in
// memory. It is bounded, so it cannot be used to exhaust memory.
type ttlStore[T any] struct {
	mu sync.Mutex
	m  map[string]*ttlEntry[T]
}

type ttlEntry[T any] struct {
	v       T
	expires time.Time
}

const ttlStoreMax = 10000

func (s *ttlStore[T]) put(v T, ttl time.Duration) (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	id := base64.RawURLEncoding.EncodeToString(b)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]*ttlEntry[T]{}
	}
	now := time.Now()
	if len(s.m) >= ttlStoreMax/2 {
		for k, e := range s.m {
			if now.After(e.expires) {
				delete(s.m, k)
			}
		}
	}
	if len(s.m) >= ttlStoreMax {
		return "", &problem{Status: http.StatusServiceUnavailable, Title: "Busy", Detail: "Too many sign-ins in progress. Try again in a few minutes."}
	}
	s.m[id] = &ttlEntry[T]{v: v, expires: now.Add(ttl)}
	return id, nil
}

// update runs fn on a live entry; fn returns false to delete it.
func (s *ttlStore[T]) update(id string, fn func(*T) bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[id]
	if !ok || time.Now().After(e.expires) {
		delete(s.m, id)
		return false
	}
	if !fn(&e.v) {
		delete(s.m, id)
	}
	return true
}

func (s *ttlStore[T]) take(id string) (T, bool) {
	var v T
	ok := s.update(id, func(p *T) bool { v = *p; return false })
	return v, ok
}

// mfaStep is a sign-in waiting for its second factor.
type mfaStep struct {
	userID   string
	attempts int
}

// challenge is an issued passkey challenge.
type challenge struct {
	bytes   []byte
	userID  string // "" for a passwordless sign-in
	purpose string // "register", "mfa" or "login"
}

const (
	mfaStepTTL    = 5 * time.Minute
	challengeTTL  = 3 * time.Minute
	mfaMaxTries   = 5
	recoveryCount = 10
)

func totpContext(userID string) string { return "totp:" + userID }

// relyingParty describes this server for passkeys.
func (s *Server) relyingParty(r *http.Request) (*webauthn.RP, error) {
	var name, public string
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		if name, err = s.settings.Str(tx, settings.Platform, "", "instance.name"); err != nil {
			return err
		}
		public, err = s.settings.Str(tx, settings.Platform, "", "instance.public_url")
		return err
	}); err != nil {
		return nil, err
	}
	if public != "" {
		u, err := url.Parse(public)
		if err == nil && u.Hostname() != "" {
			return &webauthn.RP{ID: u.Hostname(), Name: name, Origins: []string{u.Scheme + "://" + u.Host}}, nil
		}
	}
	host := r.Host
	hostname := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		hostname = h
	}
	if net.ParseIP(strings.Trim(hostname, "[]")) != nil {
		return nil, &problem{Status: http.StatusBadRequest, Title: "Passkeys unavailable", Code: "passkeys_unavailable",
			Detail: "Passkeys need a domain name, not an IP address. Open MailDaemon at its domain name over HTTPS (or at localhost), or set Public address in the platform settings."}
	}
	return &webauthn.RP{ID: hostname, Name: name, Origins: []string{"https://" + host, "http://" + host}}, nil
}

// ---- sign-in with a second factor ----

// startMFA answers a correct password for a user with two-factor
// authentication: no session yet, but a token for the second step.
func (s *Server) startMFA(w http.ResponseWriter, u *store.User) error {
	token, err := s.mfaSteps.put(mfaStep{userID: u.ID}, mfaStepTTL)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"mfa_required": true, "mfa_token": token,
		"methods": map[string]bool{"totp": u.TOTPEnabled, "passkey": u.Passkeys > 0, "recovery": u.RecoveryCodesLeft > 0}})
	return nil
}

type mfaRequest struct {
	Token        string                      `json:"mfa_token"`
	Code         string                      `json:"code"`
	RecoveryCode string                      `json:"recovery_code"`
	ChallengeID  string                      `json:"challenge_id"`
	Credential   *webauthn.AssertionResponse `json:"credential"`
}

var errMFAExpired = &problem{Status: http.StatusUnauthorized, Title: "Sign-in expired", Code: "mfa_expired",
	Detail: "The sign-in took too long or had too many wrong codes. Enter your password again."}

// loginMFA completes a sign-in with a second factor.
func (s *Server) loginMFA(w http.ResponseWriter, r *http.Request) error {
	var req mfaRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	var userID string
	allowed := false
	s.mfaSteps.update(req.Token, func(st *mfaStep) bool {
		userID = st.userID
		st.attempts++
		allowed = st.attempts <= mfaMaxTries
		return allowed
	})
	if !allowed {
		return errMFAExpired
	}
	key := "mfa:" + userID
	if !s.limiter.Allow(key) {
		return &problem{Status: http.StatusTooManyRequests, Title: "Too many attempts",
			Detail: "Too many wrong codes. Wait 15 minutes and try again."}
	}
	var method string
	err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		u, err := tx.UserByID(userID)
		if err != nil {
			return err
		}
		if u.Disabled || u.TenantDisabled {
			return forbidden("This account is disabled. Contact your administrator.")
		}
		switch {
		case req.Code != "":
			method = "authenticator app"
			if err := s.checkTOTP(tx, u, req.Code); err != nil {
				return err
			}
		case req.RecoveryCode != "":
			method = "recovery code"
			ok, err := tx.UseRecoveryCode(u.ID, mfa.HashRecoveryCode(req.RecoveryCode))
			if err != nil {
				return err
			}
			if !ok {
				return badRequest("recovery_code", "This recovery code is wrong or was already used.")
			}
		case req.Credential != nil:
			method = "passkey"
			if _, err := s.checkAssertion(tx, r, req.ChallengeID, "mfa", userID, req.Credential); err != nil {
				return err
			}
		default:
			return badRequest("code", "Enter the code from your authenticator app.")
		}
		if err := s.audit(tx, r, u, u.TenantID, "auth.login", "With password and "+method); err != nil {
			return err
		}
		return s.startSession(w, r, tx, u)
	})
	var p *problem
	if errors.As(err, &p) && p.Status == http.StatusBadRequest {
		s.limiter.Fail(key)
		_ = s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
			if u, err := tx.UserByID(userID); err == nil {
				return s.audit(tx, r, u, u.TenantID, "auth.mfa_failed", "Wrong "+method)
			}
			return nil
		})
	}
	if err != nil {
		return err
	}
	s.mfaSteps.take(req.Token)
	s.limiter.Reset(key)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

// checkTOTP verifies an authenticator code and marks it used.
func (s *Server) checkTOTP(tx *store.Tx, u *store.User, code string) error {
	if u.TOTPSecret == "" {
		return badRequest("code", "No authenticator app is set up. Use another method.")
	}
	secret, err := s.settings.Sealer.Open(u.TOTPSecret, totpContext(u.ID))
	if err != nil {
		return err
	}
	step, ok := mfa.Verify(secret, code, time.Now())
	if !ok {
		return badRequest("code", "The code is wrong. Check that your device's clock is correct and enter the current code.")
	}
	fresh, err := tx.UseTOTPStep(u.ID, step)
	if err != nil {
		return err
	}
	if !fresh {
		return badRequest("code", "This code was already used. Wait for the next one.")
	}
	return nil
}

// ---- passkeys: sign-in ----

type passkeyOptionsRequest struct {
	Token string `json:"mfa_token"` // set for the second step of a password sign-in
}

// passkeyLoginOptions issues a challenge for signing in with a passkey,
// either as the second step after a password or on its own.
func (s *Server) passkeyLoginOptions(w http.ResponseWriter, r *http.Request) error {
	var req passkeyOptionsRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	key := "passkey-options:" + limitIP(r)
	if !s.openLimiter.Allow(key) {
		return &problem{Status: http.StatusTooManyRequests, Title: "Too many attempts",
			Detail: "Too many passkey sign-ins were started. Wait 15 minutes and try again."}
	}
	s.openLimiter.Fail(key) // every challenge counts
	rp, err := s.relyingParty(r)
	if err != nil {
		return err
	}
	ch := challenge{purpose: "login"}
	uv := "required"
	allow := []map[string]string{}
	if req.Token != "" {
		if !s.mfaSteps.update(req.Token, func(st *mfaStep) bool { ch.userID = st.userID; return true }) {
			return errMFAExpired
		}
		ch.purpose, uv = "mfa", "preferred"
		var keys []store.Passkey
		if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
			keys, err = tx.ListPasskeys(ch.userID)
			return err
		}); err != nil {
			return err
		}
		for _, k := range keys {
			allow = append(allow, map[string]string{"type": "public-key", "id": base64.RawURLEncoding.EncodeToString(k.CredentialID)})
		}
	}
	if ch.bytes, err = webauthn.NewChallenge(); err != nil {
		return err
	}
	id, err := s.challenges.put(ch, challengeTTL)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"challenge_id": id, "publicKey": map[string]any{
		"challenge": base64.RawURLEncoding.EncodeToString(ch.bytes), "rpId": rp.ID, "timeout": 120000,
		"userVerification": uv, "allowCredentials": allow}})
	return nil
}

type passkeyLoginRequest struct {
	ChallengeID string                      `json:"challenge_id"`
	Credential  *webauthn.AssertionResponse `json:"credential"`
}

// passkeyLogin signs in with a passkey alone. The passkey must verify the
// user (PIN, fingerprint or face), so it counts as two factors.
func (s *Server) passkeyLogin(w http.ResponseWriter, r *http.Request) error {
	var req passkeyLoginRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if req.Credential == nil {
		return badRequest("credential", "No passkey was sent.")
	}
	ipKey := "ip:" + limitIP(r)
	if !s.limiter.Allow(ipKey) {
		return &problem{Status: http.StatusTooManyRequests, Title: "Too many attempts",
			Detail: "Too many failed sign-ins. Wait 15 minutes and try again."}
	}
	err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		u, err := s.checkAssertion(tx, r, req.ChallengeID, "login", "", req.Credential)
		if err != nil {
			return err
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
		if err := s.audit(tx, r, u, u.TenantID, "auth.login", "With a passkey"); err != nil {
			return err
		}
		return s.startSession(w, r, tx, u)
	})
	var p *problem
	if errors.As(err, &p) && p.Status == http.StatusBadRequest {
		s.limiter.Fail(ipKey)
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

// checkAssertion verifies a passkey sign-in against an issued challenge and
// returns the passkey's user. wantUser is "" when any user may sign in.
func (s *Server) checkAssertion(tx *store.Tx, r *http.Request, challengeID, purpose, wantUser string, cred *webauthn.AssertionResponse) (*store.User, error) {
	ch, ok := s.challenges.take(challengeID)
	if !ok || ch.purpose != purpose || (purpose == "mfa" && ch.userID != wantUser) {
		return nil, badRequest("credential", "The passkey request expired. Try again.")
	}
	rp, err := s.relyingParty(r)
	if err != nil {
		return nil, err
	}
	credID, err := cred.CredentialID()
	if err != nil {
		return nil, badRequest("credential", "The browser sent an unreadable passkey.")
	}
	key, err := tx.PasskeyByCredential(credID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, badRequest("credential", "This passkey is not registered here. It may have been removed.")
	} else if err != nil {
		return nil, err
	}
	if wantUser != "" && key.UserID != wantUser {
		return nil, badRequest("credential", "This passkey belongs to another account.")
	}
	if h := cred.UserHandle(); len(h) > 0 && string(h) != key.UserID {
		return nil, badRequest("credential", "This passkey belongs to another account.")
	}
	count, err := rp.VerifyAssertion(cred, ch.bytes, key.PublicKey, uint32(key.SignCount), purpose == "login")
	var we *webauthn.Error
	if errors.As(err, &we) {
		return nil, badRequest("credential", we.Msg)
	} else if err != nil {
		return nil, err
	}
	if err := tx.UsePasskey(key.ID, int64(count)); err != nil {
		return nil, err
	}
	return tx.UserByID(key.UserID)
}

// ---- managing your own two-factor authentication ----

// security reports the signed-in user's second factors.
func (s *Server) security(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var keys []store.Passkey
	if err := s.store.Tx(r.Context(), p.selfScope(), func(tx *store.Tx) (err error) {
		keys, err = tx.ListPasskeys(p.Real.ID)
		return err
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"totp_enabled": p.Real.TOTPEnabled, "recovery_codes_left": p.Real.RecoveryCodesLeft,
		"passkeys": keys, "required": p.MFAPolicy})
	return nil
}

// totpSetup creates a new, not yet active, authenticator secret.
func (s *Server) totpSetup(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	if p.Real.TOTPEnabled {
		return conflict("", "An authenticator app is already set up. Remove it first to set up another.")
	}
	secret, err := mfa.NewSecret()
	if err != nil {
		return err
	}
	sealed, err := s.settings.Sealer.Seal(secret, totpContext(p.Real.ID))
	if err != nil {
		return err
	}
	var issuer string
	if err := s.store.Tx(r.Context(), p.selfScope(), func(tx *store.Tx) error {
		return tx.SetTOTP(p.Real.ID, sealed, false)
	}); err != nil {
		return err
	}
	if err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		issuer, err = s.settings.Str(tx, settings.Platform, "", "instance.name")
		return err
	}); err != nil {
		return err
	}
	uri := mfa.URI(issuer, p.Real.Email, secret)
	qr, err := mfa.EncodeQR([]byte(uri))
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]string{"secret": secret, "uri": uri, "qr": qr.DataURI()})
	return nil
}

type codeRequest struct {
	Code string `json:"code"`
}

// totpEnable turns the authenticator on once the user enters a valid code.
func (s *Server) totpEnable(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req codeRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if p.Real.TOTPEnabled {
		return conflict("", "The authenticator app is already on.")
	}
	if p.Real.TOTPSecret == "" {
		return badRequest("", "Start the setup again.")
	}
	key := "mfa:" + p.Real.ID
	if !s.limiter.Allow(key) {
		return &problem{Status: http.StatusTooManyRequests, Title: "Too many attempts", Detail: "Too many wrong codes. Wait 15 minutes and try again."}
	}
	var codes []string
	err := s.store.Tx(r.Context(), p.selfScope(), func(tx *store.Tx) error {
		if err := s.checkTOTP(tx, p.Real, req.Code); err != nil {
			return err
		}
		if err := tx.EnableTOTP(p.Real.ID); err != nil {
			return err
		}
		var err error
		if codes, err = s.ensureRecoveryCodes(tx, p.Real); err != nil {
			return err
		}
		return s.audit(tx, r, p.Real, p.Real.TenantID, "user.mfa_added", "Authenticator app")
	})
	if errors.As(err, new(*problem)) {
		s.limiter.Fail(key)
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"recovery_codes": codes})
	return nil
}

// ensureRecoveryCodes creates recovery codes with the first second factor.
func (s *Server) ensureRecoveryCodes(tx *store.Tx, u *store.User) ([]string, error) {
	if u.RecoveryCodesLeft > 0 {
		return nil, nil
	}
	codes, hashes, err := mfa.NewRecoveryCodes(recoveryCount)
	if err != nil {
		return nil, err
	}
	return codes, tx.SetRecoveryCodes(u.ID, hashes)
}

type passwordRequest struct {
	Password string `json:"password"`
}

// confirmPassword re-checks the password before a sensitive change.
func (s *Server) confirmPassword(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req passwordRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	key := "pw:" + p.Real.ID
	if !s.limiter.Allow(key) {
		return &problem{Status: http.StatusTooManyRequests, Title: "Too many attempts", Detail: "Too many wrong passwords. Wait 15 minutes and try again."}
	}
	if !auth.VerifyPassword(p.Real.PasswordHash, req.Password) {
		s.limiter.Fail(key)
		return badRequest("password", "The password is wrong.")
	}
	return nil
}

// removeFactor removes a second factor after checking the password and that
// a required second factor stays in place.
func (s *Server) removeFactor(w http.ResponseWriter, r *http.Request, what string, remaining func(*store.User) bool, del func(*store.Tx) error) error {
	p := current(r)
	if err := s.confirmPassword(w, r); err != nil {
		return err
	}
	if p.MFAPolicy && !remaining(p.Real) {
		return conflict("", "Your administrator requires two-factor authentication. Add another authenticator app or passkey before removing this one.")
	}
	if err := s.store.Tx(r.Context(), p.selfScope(), func(tx *store.Tx) error {
		if err := del(tx); err != nil {
			return err
		}
		if !remaining(p.Real) {
			if err := tx.SetRecoveryCodes(p.Real.ID, nil); err != nil {
				return err
			}
		}
		return s.audit(tx, r, p.Real, p.Real.TenantID, "user.mfa_removed", what)
	}); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) totpDisable(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	if !p.Real.TOTPEnabled {
		return notFound()
	}
	return s.removeFactor(w, r, "Authenticator app",
		func(u *store.User) bool { return u.Passkeys > 0 },
		func(tx *store.Tx) error { return tx.SetTOTP(p.Real.ID, "", false) })
}

// newRecoveryCodes replaces the recovery codes.
func (s *Server) newRecoveryCodes(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	if err := s.confirmPassword(w, r); err != nil {
		return err
	}
	if !p.Real.HasMFA() {
		return conflict("", "Recovery codes are for two-factor authentication. Add an authenticator app or a passkey first.")
	}
	codes, hashes, err := mfa.NewRecoveryCodes(recoveryCount)
	if err != nil {
		return err
	}
	if err := s.store.Tx(r.Context(), p.selfScope(), func(tx *store.Tx) error {
		if err := tx.SetRecoveryCodes(p.Real.ID, hashes); err != nil {
			return err
		}
		return s.audit(tx, r, p.Real, p.Real.TenantID, "user.recovery_codes", "New recovery codes; the old ones stopped working")
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"recovery_codes": codes})
	return nil
}

// passkeyRegisterOptions issues a challenge for adding a passkey.
func (s *Server) passkeyRegisterOptions(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	rp, err := s.relyingParty(r)
	if err != nil {
		return err
	}
	var keys []store.Passkey
	if err := s.store.Tx(r.Context(), p.selfScope(), func(tx *store.Tx) (err error) {
		keys, err = tx.ListPasskeys(p.Real.ID)
		return err
	}); err != nil {
		return err
	}
	if len(keys) >= 20 {
		return conflict("", "You have 20 passkeys, the most allowed. Remove one first.")
	}
	ch := challenge{userID: p.Real.ID, purpose: "register"}
	if ch.bytes, err = webauthn.NewChallenge(); err != nil {
		return err
	}
	id, err := s.challenges.put(ch, challengeTTL)
	if err != nil {
		return err
	}
	exclude := []map[string]string{}
	for _, k := range keys {
		exclude = append(exclude, map[string]string{"type": "public-key", "id": base64.RawURLEncoding.EncodeToString(k.CredentialID)})
	}
	params := []map[string]any{}
	for _, a := range webauthn.Algorithms {
		params = append(params, map[string]any{"type": "public-key", "alg": a})
	}
	writeJSON(w, http.StatusOK, map[string]any{"challenge_id": id, "publicKey": map[string]any{
		"challenge": base64.RawURLEncoding.EncodeToString(ch.bytes),
		"rp":        map[string]string{"id": rp.ID, "name": rp.Name},
		"user": map[string]string{"id": base64.RawURLEncoding.EncodeToString([]byte(p.Real.ID)),
			"name": p.Real.Email, "displayName": p.Real.Name},
		"pubKeyCredParams":       params,
		"timeout":                120000,
		"attestation":            "none",
		"excludeCredentials":     exclude,
		"authenticatorSelection": map[string]any{"residentKey": "preferred", "requireResidentKey": false, "userVerification": "preferred"},
	}})
	return nil
}

type passkeyRegisterRequest struct {
	ChallengeID string                         `json:"challenge_id"`
	Name        string                         `json:"name"`
	Credential  *webauthn.RegistrationResponse `json:"credential"`
}

// passkeyRegister stores a new passkey.
func (s *Server) passkeyRegister(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req passkeyRegisterRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	name, err := clean("name", "Name", req.Name, 1, 60)
	if err != nil {
		return err
	}
	if req.Credential == nil {
		return badRequest("credential", "No passkey was sent.")
	}
	ch, ok := s.challenges.take(req.ChallengeID)
	if !ok || ch.purpose != "register" || ch.userID != p.Real.ID {
		return badRequest("credential", "The passkey request expired. Try again.")
	}
	rp, err := s.relyingParty(r)
	if err != nil {
		return err
	}
	cred, err := rp.VerifyRegistration(req.Credential, ch.bytes, false)
	var we *webauthn.Error
	if errors.As(err, &we) {
		return badRequest("credential", we.Msg)
	} else if err != nil {
		return err
	}
	key := store.Passkey{UserID: p.Real.ID, TenantID: p.Real.TenantID, CredentialID: cred.ID,
		PublicKey: cred.PublicKey, SignCount: int64(cred.SignCount), Name: name}
	var codes []string
	err = s.store.Tx(r.Context(), p.selfScope(), func(tx *store.Tx) error {
		if err := tx.CreatePasskey(&key); err != nil {
			return err
		}
		var err error
		if codes, err = s.ensureRecoveryCodes(tx, p.Real); err != nil {
			return err
		}
		return s.audit(tx, r, p.Real, p.Real.TenantID, "user.mfa_added", "Passkey "+name)
	})
	if errors.Is(err, store.ErrConflict) {
		return conflict("credential", "This passkey is already registered.")
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, map[string]any{"passkey": key, "recovery_codes": codes})
	return nil
}

func (s *Server) passkeyDelete(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	id := r.PathValue("id")
	var keys []store.Passkey
	if err := s.store.Tx(r.Context(), p.selfScope(), func(tx *store.Tx) (err error) {
		keys, err = tx.ListPasskeys(p.Real.ID)
		return err
	}); err != nil {
		return err
	}
	var name string
	for _, k := range keys {
		if k.ID == id {
			name = k.Name
		}
	}
	if name == "" {
		return notFound()
	}
	return s.removeFactor(w, r, "Passkey "+name,
		func(u *store.User) bool { return u.TOTPEnabled || len(keys) > 1 },
		func(tx *store.Tx) error { return tx.DeletePasskey(id, p.Real.ID) })
}

// resetUserMFA lets an organization admin remove a user's second factors,
// for example after a lost phone.
func (s *Server) resetUserMFA(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	id := r.PathValue("id")
	if id == p.User.ID {
		return badRequest("", "Manage your own two-factor authentication under My account.")
	}
	err := s.store.Tx(r.Context(), p.scope(), func(tx *store.Tx) error {
		u, err := tx.UserByID(id)
		if err != nil {
			return err
		}
		if err := tx.SetTOTP(id, "", false); err != nil {
			return err
		}
		if err := tx.SetRecoveryCodes(id, nil); err != nil {
			return err
		}
		if err := tx.DeletePasskeys(id); err != nil {
			return err
		}
		return s.audit(tx, r, p.User, p.User.TenantID, "user.mfa_reset", u.Email)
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

// ---- platform administrators in organizations ----

type contextRequest struct {
	TenantID string `json:"tenant_id"` // "" for system administration
}

// switchContext chooses which organization a platform admin works in.
func (s *Server) switchContext(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	if !p.platformAdmin() {
		return forbidden("Only platform administrators can switch organizations.")
	}
	var req contextRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		if req.TenantID != "" {
			list, err := tx.AdminMemberships(p.Real.ID)
			if err != nil {
				return err
			}
			found := false
			for _, m := range list {
				if m.TenantID == req.TenantID {
					if m.TenantDisabled {
						return conflict("tenant_id", "This organization is disabled. Enable it under Organizations first.")
					}
					found = true
				}
			}
			if !found {
				return badRequest("tenant_id", "You are not a member of this organization. Join it under Organizations.")
			}
		}
		return tx.SetSessionTenant(p.Session.ID, req.TenantID)
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

type membershipRequest struct {
	Role string `json:"role"`
}

// joinTenant adds the platform admin to an organization, or changes their role.
func (s *Server) joinTenant(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	id := r.PathValue("id")
	var req membershipRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	role, err := cleanTenantRole(req.Role)
	if err != nil {
		return err
	}
	err = s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		if _, err := tx.TenantByID(id); err != nil {
			return err
		}
		if err := tx.SetAdminMembership(p.Real.ID, id, role); err != nil {
			return err
		}
		return s.audit(tx, r, p.Real, id, "membership.joined", p.Real.Email+" as "+role)
	})
	if errors.Is(err, store.ErrNotFound) || isBadUUID(err) {
		return notFound()
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	return nil
}

// leaveTenant removes the platform admin from an organization, together with
// their mail accounts and mail there.
func (s *Server) leaveTenant(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	id := r.PathValue("id")
	err := s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) error {
		if err := tx.DeleteAdminMembership(p.Real.ID, id); err != nil {
			return err
		}
		if err := tx.DeleteUserMailIn(p.Real.ID, id); err != nil {
			return err
		}
		if p.Session.Context == id {
			if err := tx.SetSessionTenant(p.Session.ID, ""); err != nil {
				return err
			}
		}
		return s.audit(tx, r, p.Real, id, "membership.left", p.Real.Email+"; their mail in this organization was deleted")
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
