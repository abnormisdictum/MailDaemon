// Package oauth implements Microsoft sign-in for IMAP, POP3 and SMTP with the
// OAuth 2.0 device authorization grant: the user opens a Microsoft page on any
// device and enters a short code. No redirect URL is needed, so it works
// even when MailDaemon is only reachable over plain HTTP on a LAN.
package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Scopes are the delegated permissions MailDaemon asks for.
const Scopes = "offline_access openid email https://outlook.office.com/IMAP.AccessAsUser.All " +
	"https://outlook.office.com/POP.AccessAsUser.All https://outlook.office.com/SMTP.Send"

// Microsoft holds the app registration made by the platform administrator.
type Microsoft struct {
	ClientID  string
	Tenant    string // "common", "organizations", "consumers" or a tenant id/domain
	Authority string // default https://login.microsoftonline.com (tests override it)
	HTTP      *http.Client
}

var validTenant = regexp.MustCompile(`^[A-Za-z0-9.-]{1,100}$`)

func (m Microsoft) endpoint(path string) (string, error) {
	if m.ClientID == "" {
		return "", errors.New("Microsoft sign-in is not set up: a platform administrator must enter the application (client) ID in System settings")
	}
	tenant := m.Tenant
	if tenant == "" {
		tenant = "common"
	}
	if !validTenant.MatchString(tenant) {
		return "", fmt.Errorf("invalid Microsoft tenant %q", tenant)
	}
	base := m.Authority
	if base == "" {
		base = "https://login.microsoftonline.com"
	}
	return base + "/" + tenant + "/oauth2/v2.0/" + path, nil
}

// DeviceCode is what the user needs to sign in.
type DeviceCode struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
	Message         string `json:"message"`
}

// Token is the result of a sign-in or refresh.
type Token struct {
	AccessToken  string
	RefreshToken string
	Expires      time.Time
	Email        string // from the ID token; "" after a refresh
	// Names lists every address the ID token gives for the account (email,
	// preferred_username, upn), best first. Outlook signs in an IMAP or SMTP
	// user only under the mailbox's own address, which may be any of them.
	Names    []string
	Personal bool // a personal Microsoft account (Outlook.com, Hotmail)
}

// ErrPending means the user has not finished signing in yet.
var ErrPending = errors.New("authorization pending")

// ErrSlowDown means polling too often.
var ErrSlowDown = errors.New("slow down")

// ErrExpiredGrant means the user must sign in again.
var ErrExpiredGrant = errors.New("the Microsoft sign-in has expired or was revoked; edit the account and sign in again")

func (m Microsoft) post(ctx context.Context, path string, form url.Values, out any) error {
	ep, err := m.endpoint(path)
	if err != nil {
		return err
	}
	form.Set("client_id", m.ClientID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	hc := m.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach Microsoft: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(body, &e)
		switch e.Error {
		case "authorization_pending":
			return ErrPending
		case "slow_down":
			return ErrSlowDown
		case "invalid_grant", "expired_token", "interaction_required":
			return ErrExpiredGrant
		case "authorization_declined":
			return errors.New("sign-in was declined")
		}
		desc := e.Description
		if i := strings.IndexByte(desc, '\n'); i > 0 {
			desc = desc[:i]
		}
		return fmt.Errorf("Microsoft said %s: %s", orStatus(e.Error, resp.Status), strings.TrimSpace(desc))
	}
	return json.Unmarshal(body, out)
}

func orStatus(s, status string) string {
	if s == "" {
		return status
	}
	return s
}

// StartDeviceCode begins a sign-in.
func (m Microsoft) StartDeviceCode(ctx context.Context) (*DeviceCode, error) {
	var dc DeviceCode
	if err := m.post(ctx, "devicecode", url.Values{"scope": {Scopes}}, &dc); err != nil {
		return nil, err
	}
	if dc.Interval < 1 {
		dc.Interval = 5
	}
	return &dc, nil
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	IDToken      string `json:"id_token"`
}

func (r tokenResponse) token() *Token {
	t := &Token{AccessToken: r.AccessToken, RefreshToken: r.RefreshToken,
		Expires: time.Now().Add(time.Duration(r.ExpiresIn) * time.Second)}
	c := idClaims(r.IDToken)
	t.Names, t.Personal = c.names(), c.Tid == personalTenant
	if len(t.Names) > 0 {
		t.Email = t.Names[0]
	}
	return t
}

// PollDeviceCode checks whether the user finished signing in. It returns
// ErrPending or ErrSlowDown while waiting.
func (m Microsoft) PollDeviceCode(ctx context.Context, deviceCode string) (*Token, error) {
	var r tokenResponse
	if err := m.post(ctx, "token", url.Values{
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"device_code": {deviceCode},
	}, &r); err != nil {
		return nil, err
	}
	if r.RefreshToken == "" {
		return nil, errors.New("Microsoft returned no refresh token; check that the app has the offline_access permission")
	}
	return r.token(), nil
}

// Refresh exchanges a refresh token for a new access token. Microsoft may
// return a new refresh token, which must replace the old one.
func (m Microsoft) Refresh(ctx context.Context, refreshToken string) (*Token, error) {
	var r tokenResponse
	if err := m.post(ctx, "token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"scope":         {Scopes},
	}, &r); err != nil {
		return nil, err
	}
	t := r.token()
	if t.RefreshToken == "" {
		t.RefreshToken = refreshToken
	}
	return t, nil
}

// personalTenant is the tenant of every personal Microsoft account.
const personalTenant = "9188040d-6c67-4c5b-b112-36a304b66dad"

type claims struct {
	Email             string `json:"email"`
	PreferredUsername string `json:"preferred_username"`
	UPN               string `json:"upn"`
	Tid               string `json:"tid"`
}

// names returns the addresses in the claims, without repeats.
func (c claims) names() []string {
	var out []string
	for _, n := range []string{c.Email, c.PreferredUsername, c.UPN} {
		n = strings.TrimSpace(n)
		if !strings.Contains(n, "@") {
			continue
		}
		dup := false
		for _, o := range out {
			dup = dup || strings.EqualFold(o, n)
		}
		if !dup {
			out = append(out, n)
		}
	}
	return out
}

// idClaims reads an ID token received directly from Microsoft's token
// endpoint over TLS (so its signature need not be checked).
func idClaims(idToken string) claims {
	var c claims
	parts := strings.Split(idToken, ".")
	if len(parts) < 2 {
		return c
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return c
	}
	_ = json.Unmarshal(payload, &c)
	return c
}
