package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/abnormisdictum/maildaemon/internal/actions"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/mailclient"
	"github.com/abnormisdictum/maildaemon/internal/mailparse"
	"github.com/abnormisdictum/maildaemon/internal/mailsync"
	"github.com/abnormisdictum/maildaemon/internal/oauth"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Mail endpoints. They run in the signed-in user's own scope, so row-level
// security limits them to that user's accounts and messages.

func mailScope(p *principal) (store.Scope, error) {
	if p.User.Role == store.RolePlatformAdmin {
		return store.Scope{}, &problem{Status: http.StatusForbidden, Title: "No mailbox here",
			Detail: "System administration has no mailboxes. Switch to an organization you belong to (top bar), or join one under Organizations.", Code: "no_mailbox"}
	}
	return store.UserScope(p.User.TenantID, p.User.ID), nil
}

// withMail runs fn in the user's mail scope and maps "not found".
func (s *Server) withMail(r *http.Request, fn func(*store.Tx) error) error {
	scope, err := mailScope(current(r))
	if err != nil {
		return err
	}
	err = s.store.Tx(r.Context(), scope, fn)
	if errors.Is(err, store.ErrNotFound) || isBadUUID(err) {
		return notFound()
	}
	return err
}

// ---- accounts ----

type accountRequest struct {
	Name                string  `json:"name"`
	SenderName          string  `json:"sender_name"`
	Email               string  `json:"email"`
	InProtocol          string  `json:"in_protocol"`
	InHost              string  `json:"in_host"`
	InPort              int     `json:"in_port"`
	InSecurity          string  `json:"in_security"`
	InUsername          string  `json:"in_username"`
	InPassword          *string `json:"in_password"` // nil or "": keep the stored password
	SMTPHost            string  `json:"smtp_host"`
	SMTPPort            int     `json:"smtp_port"`
	SMTPSecurity        string  `json:"smtp_security"`
	SMTPUsername        string  `json:"smtp_username"`
	SMTPPassword        *string `json:"smtp_password"`
	SyncEnabled         bool    `json:"sync_enabled"`
	SyncIntervalMinutes int     `json:"sync_interval_minutes"`
	AuthMethod          string  `json:"auth_method"`   // "password" (default) or "oauth_microsoft"
	OAuthFlowID         string  `json:"oauth_flow_id"` // a completed Microsoft sign-in
	SaveSentToServer    bool    `json:"save_sent_to_server"`
	IdleMode            string  `json:"idle_mode"`  // "off", "inbox" (default) or "all"
	AccountID           string  `json:"account_id"` // test only: use this account's stored credentials
}

func validHost(field, h string) (string, error) {
	h = strings.TrimSpace(h)
	if h == "" || len(h) > 253 || strings.ContainsAny(h, " /\\@:") && net.ParseIP(h) == nil {
		return "", badRequest(field, "Enter a server name like imap.example.com, without a port or protocol.")
	}
	return h, nil
}

// apply validates req into a. Passwords are returned in plain text when given.
func (req *accountRequest) apply(a *store.MailAccount) (inPass, smtpPass *string, err error) {
	if a.Name, err = clean("name", "Account name", req.Name, 1, 100); err != nil {
		return
	}
	if a.SenderName, err = clean("sender_name", "Your name", req.SenderName, 0, 100); err != nil {
		return
	}
	if a.Email, err = cleanEmail("email", req.Email); err != nil {
		return
	}
	if req.InProtocol != "imap" && req.InProtocol != "pop3" {
		return nil, nil, badRequest("in_protocol", "Choose IMAP or POP3.")
	}
	a.InProtocol = req.InProtocol
	if a.InHost, err = validHost("in_host", req.InHost); err != nil {
		return
	}
	if a.SMTPHost, err = validHost("smtp_host", req.SMTPHost); err != nil {
		return
	}
	for field, port := range map[string]int{"in_port": req.InPort, "smtp_port": req.SMTPPort} {
		if port < 1 || port > 65535 {
			return nil, nil, badRequest(field, "Enter a port between 1 and 65535.")
		}
	}
	a.InPort, a.SMTPPort = req.InPort, req.SMTPPort
	for field, sec := range map[string]string{"in_security": req.InSecurity, "smtp_security": req.SMTPSecurity} {
		if sec != mailclient.SecurityTLS && sec != mailclient.SecuritySTARTTLS && sec != mailclient.SecurityNone {
			return nil, nil, badRequest(field, "Choose SSL/TLS, STARTTLS or None.")
		}
	}
	a.InSecurity, a.SMTPSecurity = req.InSecurity, req.SMTPSecurity
	if a.InUsername, err = clean("in_username", "Username", req.InUsername, 1, 320); err != nil {
		return
	}
	if a.SMTPUsername, err = clean("smtp_username", "Username", req.SMTPUsername, 0, 320); err != nil {
		return
	}
	if req.SyncIntervalMinutes < 1 || req.SyncIntervalMinutes > 1440 {
		return nil, nil, badRequest("sync_interval_minutes", "Enter a number of minutes between 1 and 1440.")
	}
	a.SyncEnabled, a.SyncIntervalMinutes = req.SyncEnabled, req.SyncIntervalMinutes
	switch req.AuthMethod {
	case "", "password":
		a.AuthMethod = "password"
	case "oauth_microsoft":
		a.AuthMethod = "oauth_microsoft"
	default:
		return nil, nil, badRequest("auth_method", "Choose password or Microsoft sign-in.")
	}
	a.SaveSentToServer = req.SaveSentToServer && a.InProtocol == "imap"
	switch req.IdleMode {
	case "off", "inbox", "all":
		a.IdleMode = req.IdleMode
	case "":
		if a.IdleMode == "" {
			a.IdleMode = "inbox"
		}
	default:
		return nil, nil, badRequest("idle_mode", "Choose off, the inbox only, or every folder.")
	}
	for field, pw := range map[string]*string{"in_password": req.InPassword, "smtp_password": req.SMTPPassword} {
		if pw != nil && len(*pw) > 1024 {
			return nil, nil, badRequest(field, "The password is too long.")
		}
	}
	if req.InPassword != nil && *req.InPassword != "" {
		inPass = req.InPassword
	}
	if req.SMTPPassword != nil && *req.SMTPPassword != "" {
		smtpPass = req.SMTPPassword
	}
	return inPass, smtpPass, nil
}

func (s *Server) seal(a *store.MailAccount, inPass, smtpPass *string) error {
	var err error
	if inPass != nil {
		if a.InPassword, err = s.settings.Sealer.Seal(*inPass, mailsync.PasswordContext(a.ID, "in")); err != nil {
			return err
		}
	}
	if smtpPass != nil {
		if a.SMTPPassword, err = s.settings.Sealer.Seal(*smtpPass, mailsync.PasswordContext(a.ID, "smtp")); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var list []store.MailAccount
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		list, err = tx.ListMailAccounts(p.User.ID)
		return err
	}); err != nil {
		return err
	}
	for i := range list {
		list[i].IdleStatus = s.sync.IdleStatus(list[i].ID)
	}
	writeJSON(w, http.StatusOK, list)
	return nil
}

func (s *Server) createAccount(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req accountRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	a := store.MailAccount{ID: store.NewID(), TenantID: p.User.TenantID, UserID: p.User.ID}
	inPass, smtpPass, err := req.apply(&a)
	if err != nil {
		return err
	}
	empty := ""
	if a.AuthMethod == "oauth_microsoft" {
		if tok := s.peekFlow(req.OAuthFlowID, p.User.ID); tok != nil {
			if err := s.verifyMicrosoft(r.Context(), &a, tok); err != nil {
				return err
			}
		}
		tok, err := s.takeFlow(req.OAuthFlowID, p.User.ID)
		if err != nil {
			return err
		}
		inPass, smtpPass = &empty, &empty
		if err := s.sealTokens(&a, tok); err != nil {
			return err
		}
	} else if inPass == nil {
		return badRequest("in_password", "Enter the password for the incoming server.")
	}
	if smtpPass == nil {
		smtpPass = &empty
	}
	if err := s.seal(&a, inPass, smtpPass); err != nil {
		return err
	}
	if err := s.withMail(r, func(tx *store.Tx) error { return tx.CreateMailAccount(&a) }); err != nil {
		return err
	}
	s.sync.Kick()
	writeJSON(w, http.StatusCreated, a)
	return nil
}

func (s *Server) updateAccount(w http.ResponseWriter, r *http.Request) error {
	var req accountRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	// A new Microsoft sign-in: check the mailbox before saving, outside the
	// transaction, and keep the address Outlook knows it by.
	if req.AuthMethod == "oauth_microsoft" && req.OAuthFlowID != "" {
		if tok := s.peekFlow(req.OAuthFlowID, current(r).User.ID); tok != nil {
			var probe store.MailAccount
			if _, _, err := req.apply(&probe); err != nil {
				return err
			}
			if err := s.verifyMicrosoft(r.Context(), &probe, tok); err != nil {
				return err
			}
			req.InUsername, req.SMTPUsername = probe.InUsername, probe.SMTPUsername
		}
	}
	var a *store.MailAccount
	err := s.withMail(r, func(tx *store.Tx) error {
		var err error
		if a, err = tx.MailAccountByID(r.PathValue("id")); err != nil {
			return err
		}
		wasOAuth := a.AuthMethod == "oauth_microsoft"
		inPass, smtpPass, err := req.apply(a)
		if err != nil {
			return err
		}
		switch {
		case a.AuthMethod == "oauth_microsoft" && req.OAuthFlowID != "":
			tok, err := s.takeFlow(req.OAuthFlowID, current(r).User.ID)
			if err != nil {
				return err
			}
			if err := s.sealTokens(a, tok); err != nil {
				return err
			}
		case a.AuthMethod == "oauth_microsoft" && !wasOAuth:
			return badRequest("oauth_flow_id", "Sign in with Microsoft before saving.")
		case a.AuthMethod == "password" && wasOAuth && inPass == nil:
			return badRequest("in_password", "Enter the password for the incoming server.")
		}
		if err := s.seal(a, inPass, smtpPass); err != nil {
			return err
		}
		if err := tx.UpdateMailAccount(a); err != nil {
			return err
		}
		a, err = tx.MailAccountByID(a.ID)
		return err
	})
	if err != nil {
		return err
	}
	s.sync.Kick()
	writeJSON(w, http.StatusOK, a)
	return nil
}

func (s *Server) deleteAccount(w http.ResponseWriter, r *http.Request) error {
	if err := s.withMail(r, func(tx *store.Tx) error { return tx.DeleteMailAccount(r.PathValue("id")) }); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) syncAccountNow(w http.ResponseWriter, r *http.Request) error {
	if err := s.withMail(r, func(tx *store.Tx) error { return tx.RequestSync(r.PathValue("id")) }); err != nil {
		return err
	}
	s.sync.Kick()
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
	return nil
}

type checkResult struct {
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// testAccount signs in to the incoming and outgoing servers with the values
// in the form, without saving them.
func (s *Server) testAccount(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req accountRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	key := "mailtest:" + p.User.ID
	if !s.limiter.Allow(key) {
		return &problem{Status: http.StatusTooManyRequests, Title: "Too many tests",
			Detail: "Too many connection tests. Wait 15 minutes and try again."}
	}
	s.limiter.Fail(key) // every test counts toward the limit
	a := store.MailAccount{ID: req.AccountID}
	inPass, smtpPass, err := req.apply(&a)
	if err != nil {
		return err
	}
	var token string
	var msTok *oauth.Token // a new Microsoft sign-in, with the account's addresses
	if a.AuthMethod == "oauth_microsoft" {
		if tok := s.peekFlow(req.OAuthFlowID, p.User.ID); tok != nil {
			token, msTok = tok.AccessToken, tok
		} else if req.AccountID != "" {
			var stored *store.MailAccount
			if err := s.withMail(r, func(tx *store.Tx) (err error) {
				stored, err = tx.MailAccountByID(req.AccountID)
				return err
			}); err != nil {
				return err
			}
			if stored.AuthMethod != "oauth_microsoft" {
				return badRequest("oauth_flow_id", "Sign in with Microsoft first.")
			}
			in, _, err := s.sync.Endpoints(r.Context(), stored)
			if err != nil {
				return badRequest("oauth_flow_id", err.Error())
			}
			// Which Microsoft account the saved sign-in is for, to tell
			// apart a sign-in for the wrong account.
			names, err := s.sync.SignInNames(r.Context(), stored.ID)
			if err != nil {
				return badRequest("oauth_flow_id", "The saved Microsoft sign-in no longer works ("+err.Error()+"). Sign in with Microsoft again.")
			}
			if in, _, err = s.sync.Endpoints(r.Context(), stored); err != nil { // the refresh made a new token
				return badRequest("oauth_flow_id", err.Error())
			}
			token, msTok = in.OAuthToken, &oauth.Token{Names: names}
		} else {
			return badRequest("oauth_flow_id", "Sign in with Microsoft first.")
		}
	} else if (inPass == nil || smtpPass == nil) && req.AccountID != "" {
		if err := s.withMail(r, func(tx *store.Tx) error {
			stored, err := tx.MailAccountByID(req.AccountID)
			if err != nil {
				return err
			}
			if inPass == nil {
				pw, err := s.settings.Sealer.Open(stored.InPassword, mailsync.PasswordContext(stored.ID, "in"))
				if err != nil {
					return err
				}
				inPass = &pw
			}
			if smtpPass == nil {
				pw, err := s.settings.Sealer.Open(stored.SMTPPassword, mailsync.PasswordContext(stored.ID, "smtp"))
				if err != nil {
					return err
				}
				smtpPass = &pw
			}
			return nil
		}); err != nil {
			return err
		}
	}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	dialer, maxBytes, err := s.sync.Policy(r.Context())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()

	var in, out checkResult
	if token != "" {
		// Find the address Outlook knows the mailbox by first: the outgoing
		// test uses it too.
		ep := mailclient.Endpoint{Host: a.InHost, Port: a.InPort, Security: a.InSecurity, Username: a.InUsername, OAuthToken: token}
		a.InUsername, in = microsoftIncoming(ctx, dialer, ep, a.InProtocol, maxBytes, msTok)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if token != "" {
			return
		}
		ep := mailclient.Endpoint{Host: a.InHost, Port: a.InPort, Security: a.InSecurity, Username: a.InUsername,
			Password: str(inPass), OAuthToken: token}
		in = checkIncoming(ctx, dialer, ep, a.InProtocol, maxBytes)
	}()
	go func() {
		defer wg.Done()
		ep := mailclient.Endpoint{Host: a.SMTPHost, Port: a.SMTPPort, Security: a.SMTPSecurity, Username: a.SMTPUsername,
			Password: str(smtpPass), OAuthToken: token}
		if token != "" {
			ep.Username = a.InUsername
		}
		if err := mailclient.TestSMTP(ctx, dialer, ep); err != nil {
			out = checkResult{Detail: err.Error()}
		} else {
			out = checkResult{OK: true, Detail: "Connected and signed in."}
		}
	}()
	wg.Wait()
	if msTok != nil && len(msTok.Names) > 0 {
		who := "The Microsoft sign-in is for " + strings.Join(msTok.Names, " / ") + ". "
		if !slices.ContainsFunc(msTok.Names, func(n string) bool { return strings.EqualFold(n, a.InUsername) }) {
			who += "That is not " + a.InUsername + ": sign in with Microsoft again, in a private browser window, and choose " + a.InUsername + ". "
		}
		in.Detail = who + in.Detail
	}
	res := map[string]any{"incoming": in, "smtp": out}
	if token != "" && in.OK {
		res["username"] = a.InUsername // the address that worked, for the form
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

// verifyMicrosoft signs in to a Microsoft mailbox before it is saved, and
// settles its username on the address Outlook knows it by. A refusal stops
// the save with an explanation; a server that cannot be reached does not.
func (s *Server) verifyMicrosoft(ctx context.Context, a *store.MailAccount, tok *oauth.Token) error {
	dialer, maxBytes, err := s.sync.Policy(ctx)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	ep := mailclient.Endpoint{Host: a.InHost, Port: a.InPort, Security: a.InSecurity, Username: a.InUsername, OAuthToken: tok.AccessToken}
	user, res := microsoftIncoming(ctx, dialer, ep, a.InProtocol, maxBytes, tok)
	if !res.OK && strings.HasPrefix(res.Detail, "Outlook refused") {
		return badRequest("oauth_flow_id", res.Detail)
	}
	if user != a.InUsername {
		if a.SMTPUsername == "" || strings.EqualFold(a.SMTPUsername, a.InUsername) {
			a.SMTPUsername = user
		}
		a.InUsername = user
	}
	return nil
}

// microsoftIncoming signs in to a Microsoft mailbox with a token. Outlook
// accepts the token only together with the mailbox's own address, so after
// the username in the form it tries each address Microsoft gave for the
// account. It returns the username that worked (else the one in the form)
// and, when none did, an explanation of what Outlook's refusal can mean.
func microsoftIncoming(ctx context.Context, d mailclient.Dialer, ep mailclient.Endpoint, protocol string, maxBytes int64, tok *oauth.Token) (string, checkResult) {
	names := []string{ep.Username}
	personal := false
	if tok != nil {
		personal = tok.Personal
		for _, n := range tok.Names {
			if !slices.ContainsFunc(names, func(o string) bool { return strings.EqualFold(o, n) }) {
				names = append(names, n)
			}
		}
	}
	var last checkResult
	var tried []string
	for _, n := range names {
		if n == "" {
			continue
		}
		e := ep
		e.Username = n
		last = checkIncoming(ctx, d, e, protocol, maxBytes)
		if last.OK {
			return n, last
		}
		tried = append(tried, n)
		if !strings.Contains(last.Detail, "sign-in failed") {
			return ep.Username, last // not a refusal: no use trying other names
		}
	}
	last.Detail = microsoftRefusal(tried, personal, last.Detail)
	return ep.Username, last
}

// microsoftRefusal explains Outlook's answer to a refused sign-in, which is
// the same whatever the cause.
func microsoftRefusal(tried []string, personal bool, detail string) string {
	imap := "IMAP is off for the mailbox. For Outlook.com, Hotmail and Live accounts it is off until you turn it on: in Outlook on the web open Settings → Mail → Forwarding and IMAP and turn on “Let devices and apps use IMAP”, then Save."
	if !personal {
		imap = "IMAP is off for the mailbox. For a work or school mailbox, the organization's Microsoft 365 administrator must allow IMAP for it (and for a personal Outlook.com mailbox, Settings → Mail → Forwarding and IMAP → “Let devices and apps use IMAP”)."
	}
	if strings.Contains(detail, "authenticated but not connected") {
		return "Microsoft accepted the sign-in, but Outlook would not open a mailbox for " + strings.Join(tried, " or ") + " over IMAP (" + detail + "). Most often:\n" +
			"1. " + imap + "\n" +
			"2. You signed in to Microsoft with a different account than the mailbox you are adding: the code page may use the account already signed in in that browser. Sign in again from a private window and choose the right account."
	}
	return "Outlook refused the sign-in for " + strings.Join(tried, " and ") + " (" + detail + "). Outlook gives this same answer for several causes:\n" +
		"1. " + imap + "\n" +
		"2. You signed in to Microsoft with a different account than the mailbox you are adding: the code page may use the account already signed in in that browser. Sign in again from a private window and choose the right account.\n" +
		"3. The Microsoft account has no Outlook mailbox, for example one that uses another provider's address."
}

func checkIncoming(ctx context.Context, d mailclient.Dialer, ep mailclient.Endpoint, protocol string, maxBytes int64) checkResult {
	if protocol == "pop3" {
		c, err := mailclient.DialPOP3(ctx, d, ep)
		if err != nil {
			return checkResult{Detail: err.Error()}
		}
		defer c.Close()
		if err := c.Authenticate(ep); err != nil {
			return checkResult{Detail: err.Error()}
		}
		list, err := c.UIDL()
		if err != nil {
			return checkResult{Detail: err.Error()}
		}
		return checkResult{OK: true, Detail: "Signed in. " + strconv.Itoa(len(list)) + " message(s) on the server."}
	}
	c, err := mailclient.DialIMAP(ctx, d, ep, maxBytes)
	if err != nil {
		return checkResult{Detail: err.Error()}
	}
	defer c.Close()
	if err := c.Authenticate(ep); err != nil {
		return checkResult{Detail: err.Error()}
	}
	boxes, err := c.List()
	if err != nil {
		return checkResult{Detail: err.Error()}
	}
	return checkResult{OK: true, Detail: "Signed in. " + strconv.Itoa(len(boxes)) + " folder(s) found."}
}

// ---- mailboxes and messages ----

func (s *Server) listMailboxes(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var list []store.Mailbox
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		list, err = tx.ListMailboxes(p.User.ID)
		return err
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, list)
	return nil
}

// listOptions reads the list filters and sort order from a query string:
// mailbox, q, from, unread (1 or 0), attachments (1), since and until
// (YYYY-MM-DD, until inclusive), sort (date, from, subject, size) and
// order (asc or desc).
func listOptions(q url.Values) (store.ListOptions, error) {
	o := store.ListOptions{MailboxID: q.Get("mailbox"), Query: strings.TrimSpace(q.Get("q")),
		From: strings.TrimSpace(q.Get("from")), Attachments: q.Get("attachments") == "1",
		Sort: q.Get("sort"), Asc: q.Get("order") == "asc"}
	if len(o.Query) > 200 || len(o.From) > 200 {
		return o, badRequest("q", "The search text is too long.")
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 200 {
			return o, badRequest("limit", "The page size must be 1 to 200.")
		}
		o.Limit = n
	}
	switch q.Get("starred") {
	case "1", "0":
		v := q.Get("starred") == "1"
		o.Starred = &v
	}
	if v := q.Get("importance"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < -1 || n > 1 {
			return o, badRequest("importance", "Importance is -1, 0 or 1.")
		}
		o.Importance = &n
	}
	o.Tag = strings.ToLower(strings.TrimSpace(q.Get("tag")))
	o.AccountID = q.Get("account")
	switch q.Get("unread") {
	case "1":
		t := true
		o.Unread = &t
	case "0":
		f := false
		o.Unread = &f
	}
	switch o.Sort {
	case "", "date", "from", "subject", "size":
	default:
		return o, badRequest("sort", "Sort by date, from, subject or size.")
	}
	for _, f := range []struct {
		name string
		dst  **time.Time
		add  int
	}{{"since", &o.Since, 0}, {"until", &o.Until, 1}} {
		if v := q.Get(f.name); v != "" {
			t, err := time.ParseInLocation("2006-01-02", v, time.Local)
			if err != nil {
				return o, badRequest(f.name, "Enter a date like 2026-12-31.")
			}
			t = t.AddDate(0, 0, f.add)
			*f.dst = &t
		}
	}
	return o, nil
}

func (s *Server) listMessages(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	q := r.URL.Query()
	o, err := listOptions(q)
	if err != nil {
		return err
	}
	if c := q.Get("after"); c != "" {
		b, err := base64.RawURLEncoding.DecodeString(c)
		if err != nil {
			return badRequest("after", "Invalid cursor.")
		}
		o.After = string(b)
	}
	var list []store.MessageSummary
	var next string
	total := -1
	err = s.withMail(r, func(tx *store.Tx) (err error) {
		if list, next, err = tx.ListMessages(p.User.ID, o); err != nil {
			return err
		}
		if o.After == "" { // the first page also reports how many match
			total, err = tx.CountMessages(p.User.ID, o)
		}
		return err
	})
	if errors.Is(err, store.ErrBadCursor) || isBadUUID(err) || err != nil && strings.Contains(err.Error(), "invalid input syntax") {
		return badRequest("after", "Invalid cursor.")
	}
	if err != nil {
		return err
	}
	out := map[string]any{"messages": list, "next": ""}
	if next != "" {
		out["next"] = base64.RawURLEncoding.EncodeToString([]byte(next))
	}
	if total >= 0 {
		out["total"] = total
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// actor is the signed-in user, deciding about messages by hand.
func actor(p *principal) actions.Actor {
	return actions.Actor{TenantID: p.User.TenantID, UserID: p.User.ID, ByHand: true}
}

// updateMessageRequest changes a message; fields left out stay as they are.
type updateMessageRequest struct {
	Seen       *bool    `json:"seen"`
	Starred    *bool    `json:"starred"`
	Importance *int     `json:"importance"`
	AddTags    []string `json:"add_tags"`
	RemoveTags []string `json:"remove_tags"`
}

func (req updateMessageRequest) actions() []actions.Action {
	var list []actions.Action
	if req.Seen != nil {
		list = append(list, actions.Action{Type: map[bool]string{true: "seen", false: "unseen"}[*req.Seen]})
	}
	if req.Starred != nil {
		list = append(list, actions.Action{Type: map[bool]string{true: "star", false: "unstar"}[*req.Starred]})
	}
	if req.Importance != nil {
		list = append(list, actions.Action{Type: "importance", Importance: *req.Importance})
	}
	if len(req.AddTags) > 0 {
		list = append(list, actions.Action{Type: "tag", Tags: req.AddTags})
	}
	if len(req.RemoveTags) > 0 {
		list = append(list, actions.Action{Type: "untag", Tags: req.RemoveTags})
	}
	return list
}

// applyToMessage validates and applies actions to one message in one
// transaction, then wakes the sync worker if the server must follow.
func (s *Server) applyToMessage(r *http.Request, id string, list []actions.Action) error {
	for i := range list {
		if err := list[i].Validate(); err != nil {
			return err
		}
	}
	queued := false
	err := s.withMail(r, func(tx *store.Tx) error {
		for _, a := range list {
			q, err := actions.Apply(tx, actor(current(r)), id, a)
			if err != nil {
				return err
			}
			queued = queued || q
		}
		return nil
	})
	if isBadUUID(err) {
		return notFound()
	}
	if err != nil {
		return err
	}
	if queued {
		s.sync.Kick()
	}
	return nil
}

func (s *Server) updateMessage(w http.ResponseWriter, r *http.Request) error {
	var req updateMessageRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if err := s.applyToMessage(r, r.PathValue("id"), req.actions()); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func checkFrom(from string) error {
	if from != "maildaemon" && from != "server" {
		return badRequest("from", "Choose where to delete the message: from=maildaemon or from=server.")
	}
	return nil
}

func (s *Server) deleteMessage(w http.ResponseWriter, r *http.Request) error {
	from := r.URL.Query().Get("from")
	if err := checkFrom(from); err != nil {
		return err
	}
	if err := s.applyToMessage(r, r.PathValue("id"), []actions.Action{{Type: "delete", FromServer: from == "server"}}); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type moveRequest struct {
	MailboxID string `json:"mailbox_id"`
}

func (s *Server) moveMessage(w http.ResponseWriter, r *http.Request) error {
	var req moveRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if err := s.applyToMessage(r, r.PathValue("id"), []actions.Action{{Type: "move", MailboxID: req.MailboxID}}); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// bulkRequest applies one action to many messages: the listed ids, or every
// message a filter matches (the same query parameters as the list, as an
// object of strings).
type bulkRequest struct {
	IDs    []string          `json:"ids"`
	Filter map[string]string `json:"filter"`
	actions.Action
	// Older field names, still accepted.
	Kind string `json:"action"`
	From string `json:"from"`
}

const bulkMax = 5000

type bulkFailure struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type bulkResult struct {
	Done   int           `json:"done"`
	Failed []bulkFailure `json:"failed"`
}

// bulkApply applies an action to many messages, each in its own
// transaction, so one that cannot be changed (say, a move into another
// account's folder) does not stop the others.
func (s *Server) bulkApply(r *http.Request, who actions.Actor, ids []string, a actions.Action) (bulkResult, error) {
	res := bulkResult{Failed: []bulkFailure{}}
	queued := false
	for _, id := range ids {
		var q bool
		err := s.withMail(r, func(tx *store.Tx) (err error) {
			q, err = actions.Apply(tx, who, id, a)
			return err
		})
		var ae *actions.Error
		var pr *problem
		switch {
		case err == nil:
			res.Done++
			queued = queued || q
		case errors.As(err, &ae):
			res.Failed = append(res.Failed, bulkFailure{id, ae.Msg})
		case errors.As(err, &pr):
			res.Failed = append(res.Failed, bulkFailure{id, pr.Detail})
		case errors.Is(err, store.ErrNotFound) || isBadUUID(err):
			res.Failed = append(res.Failed, bulkFailure{id, "The message no longer exists."})
		default:
			return res, err
		}
	}
	if queued {
		s.sync.Kick()
	}
	return res, nil
}

// selectIDs resolves a bulk selection: explicit ids, or a list filter.
func (s *Server) selectIDs(r *http.Request, ids []string, filter map[string]string, scope *store.MailScope) ([]string, error) {
	if filter != nil {
		q := url.Values{}
		for k, v := range filter {
			q.Set(k, v)
		}
		o, err := listOptions(q)
		if err != nil {
			return nil, err
		}
		o.Scope = scope
		if err := s.withMail(r, func(tx *store.Tx) (err error) {
			ids, err = tx.MessageIDs(current(r).User.ID, o, bulkMax+1)
			return err
		}); err != nil {
			return nil, err
		}
	}
	if len(ids) == 0 {
		return nil, badRequest("ids", "Select at least one message.")
	}
	if len(ids) > bulkMax {
		return nil, badRequest("ids", fmt.Sprintf("At most %d messages can be changed at once. Narrow the filter.", bulkMax))
	}
	return ids, nil
}

func (s *Server) bulkMessages(w http.ResponseWriter, r *http.Request) error {
	var req bulkRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	a := req.Action
	if a.Type == "" { // older form: {"action": "delete", "from": "server"}
		a.Type = req.Kind
		if req.Kind == "delete" {
			if err := checkFrom(req.From); err != nil {
				return err
			}
			a.FromServer = req.From == "server"
		}
	}
	if err := a.Validate(); err != nil {
		return err
	}
	ids, err := s.selectIDs(r, req.IDs, req.Filter, nil)
	if err != nil {
		return err
	}
	res, err := s.bulkApply(r, actor(current(r)), ids, a)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

func (s *Server) listTags(w http.ResponseWriter, r *http.Request) error {
	var list []store.TagCount
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		list, err = tx.UserTags(current(r).User.ID)
		return err
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, list)
	return nil
}

// accountChanges discards or retries an account's pending server changes.
func (s *Server) accountChanges(w http.ResponseWriter, r *http.Request) error {
	action := r.URL.Query().Get("action")
	err := s.withMail(r, func(tx *store.Tx) error {
		if _, err := tx.MailAccountByID(r.PathValue("id")); err != nil {
			return err
		}
		switch action {
		case "discard":
			return tx.DiscardOps(r.PathValue("id"))
		case "retry":
			return tx.RetryOps(r.PathValue("id"))
		}
		return badRequest("action", "Use action=retry or action=discard.")
	})
	if err != nil {
		return err
	}
	s.sync.Kick()
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// download sends bytes as a file. The type is always application/octet-stream
// (or message/rfc822), so the browser never renders mail content.
func download(w http.ResponseWriter, data []byte, filename, contentType string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func safeFilename(name, fallback string) string {
	name = strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, strings.TrimSpace(name))
	if name == "" || name == "." || name == ".." {
		return fallback
	}
	if len(name) > 200 {
		name = name[:200]
	}
	return name
}

func (s *Server) rawMessage(w http.ResponseWriter, r *http.Request) error {
	var raw []byte
	var subject string
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		raw, subject, err = tx.RawMessage(r.PathValue("id"))
		return err
	}); err != nil {
		return err
	}
	download(w, raw, safeFilename(subject, "message")+".eml", "message/rfc822")
	return nil
}

func (s *Server) partContent(w http.ResponseWriter, r *http.Request) error {
	var data []byte
	var name, ctype string
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		data, name, ctype, err = tx.PartContent(r.PathValue("id"))
		return err
	}); err != nil {
		return err
	}
	if name == "" {
		ext, _ := mime.ExtensionsByType(ctype)
		name = "part"
		if len(ext) > 0 {
			name += ext[0]
		}
	}
	download(w, data, safeFilename(name, "attachment"), "application/octet-stream")
	return nil
}

// ---- sending ----

type sendRequest struct {
	AccountID   string `json:"account_id"`
	To          string `json:"to"`
	Cc          string `json:"cc"`
	Bcc         string `json:"bcc"`
	Subject     string `json:"subject"`
	Body        string `json:"body"`
	InReplyTo   string `json:"in_reply_to"`
	References  string `json:"references"`
	Attachments []struct {
		Filename    string `json:"filename"`
		ContentType string `json:"content_type"`
		Data        string `json:"data"` // base64
	} `json:"attachments"`
}

const maxSendBytes = 35 << 20

func parseList(field, s string) ([]mail.Address, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	list, err := mail.ParseAddressList(s)
	if err != nil {
		return nil, badRequest(field, "Check the addresses: "+err.Error()+". Separate several with commas.")
	}
	out := make([]mail.Address, len(list))
	for i, a := range list {
		out[i] = *a
	}
	return out, nil
}

func (s *Server) sendMessage(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req sendRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxSendBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return badRequest("", "The message could not be read. Attachments may total at most 25 MB.")
	}
	draft := mailclient.Draft{Subject: req.Subject, Body: req.Body, InReplyTo: req.InReplyTo, References: req.References}
	var err error
	if draft.To, err = parseList("to", req.To); err != nil {
		return err
	}
	if draft.Cc, err = parseList("cc", req.Cc); err != nil {
		return err
	}
	if draft.Bcc, err = parseList("bcc", req.Bcc); err != nil {
		return err
	}
	if len(draft.To)+len(draft.Cc)+len(draft.Bcc) == 0 {
		return badRequest("to", "Add at least one recipient.")
	}
	total := 0
	for _, a := range req.Attachments {
		data, err := base64.StdEncoding.DecodeString(a.Data)
		if err != nil {
			return badRequest("attachments", "An attachment could not be read: "+a.Filename)
		}
		total += len(data)
		draft.Attachments = append(draft.Attachments, mailclient.Attachment{Filename: a.Filename, ContentType: a.ContentType, Data: data})
	}
	if total > 25<<20 {
		return badRequest("attachments", "Attachments may total at most 25 MB.")
	}

	var acct *store.MailAccount
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		acct, err = tx.MailAccountByID(req.AccountID)
		return err
	}); err != nil {
		if _, ok := err.(*problem); ok {
			return badRequest("account_id", "Choose the account to send from.")
		}
		return err
	}
	draft.From = mail.Address{Name: acct.SenderName, Address: acct.Email}
	raw, rcpts, err := mailclient.Build(draft, time.Now())
	if err != nil {
		return badRequest("", err.Error())
	}
	_, ep, err := s.sync.Endpoints(r.Context(), acct)
	if err != nil {
		return badRequest("", err.Error())
	}
	dialer, _, err := s.sync.Policy(r.Context())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	if err := mailclient.Send(ctx, dialer, ep, acct.Email, rcpts, raw); err != nil {
		return &problem{Status: http.StatusBadGateway, Title: "Not sent", Detail: "The message was not sent: " + err.Error()}
	}

	// Keep a copy of exactly what was sent: in the server's Sent folder when the
	// account asks for that (uploaded through the change queue), otherwise in
	// MailDaemon's own "Sent from MailDaemon" folder.
	var id, where string
	err = s.withMail(r, func(tx *store.Tx) error {
		var mb *store.Mailbox
		upload := false
		if acct.SaveSentToServer && acct.InProtocol == "imap" {
			if sent, err := tx.ServerSentMailbox(acct.ID); err == nil {
				mb, upload = sent, true
			}
		}
		if mb == nil {
			mb = &store.Mailbox{AccountID: acct.ID, RemoteName: "maildaemon:sent", Name: "Sent from MailDaemon",
				Role: "sent", Local: true, Attributes: []string{}}
			if err := tx.UpsertMailbox(p.User.TenantID, p.User.ID, mb); err != nil {
				return err
			}
		}
		where = mb.Name
		now := time.Now().UTC()
		var err error
		id, err = tx.StoreMessage(store.NewMessage{TenantID: p.User.TenantID, UserID: p.User.ID, AccountID: acct.ID,
			MailboxID: mb.ID, InternalDate: &now, Seen: true}, mailparse.Parse(raw))
		if err != nil || !upload {
			return err
		}
		return tx.QueueOp(store.MailOp{TenantID: p.User.TenantID, UserID: p.User.ID, AccountID: acct.ID,
			Kind: "append", MessageID: id, Mailbox: mb.RemoteName, Raw: raw})
	})
	if err != nil {
		s.log.Error("message sent but the copy could not be stored", "err", err)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "warning": "Sent, but the copy could not be saved."})
		return nil
	}
	s.sync.Kick()
	resp := map[string]any{"ok": true, "id": id, "saved_in": where}
	if acct.SaveSentToServer && where == "Sent from MailDaemon" {
		resp["warning"] = "Sent. No Sent folder is known on the server yet, so the copy was kept in “Sent from MailDaemon” only."
	}
	writeJSON(w, http.StatusOK, resp)
	return nil
}

// ---- Microsoft sign-in (device code flow) ----

type oauthFlow struct {
	userID   string
	device   string
	interval time.Duration
	nextPoll time.Time
	expires  time.Time
	token    *oauth.Token
}

// Microsoft sign-ins in progress, per user and in all.
const (
	maxFlowsPerUser = 5
	maxFlows        = 1000
)

type flowStore struct {
	mu    sync.Mutex
	flows map[string]*oauthFlow
}

func (s *Server) flowsMap() *flowStore {
	s.flowOnce.Do(func() { s.flows = &flowStore{flows: map[string]*oauthFlow{}} })
	return s.flows
}

// flowsFull reports whether a user, or everyone together, has as many
// Microsoft sign-ins in progress as allowed.
func (s *Server) flowsFull(userID string) bool {
	fs := s.flowsMap()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	now, mine, live := time.Now(), 0, 0
	for _, f := range fs.flows {
		if now.Before(f.expires) {
			live++
			if f.userID == userID {
				mine++
			}
		}
	}
	return mine >= maxFlowsPerUser || live >= maxFlows
}

func (s *Server) providers(w http.ResponseWriter, r *http.Request) error {
	m, err := s.sync.Microsoft(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]bool{"microsoft": m.ClientID != ""})
	return nil
}

func (s *Server) startMicrosoft(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	if _, err := mailScope(p); err != nil {
		return err
	}
	if s.flowsFull(p.User.ID) {
		return &problem{Status: http.StatusTooManyRequests, Title: "Too many sign-ins",
			Detail: "Too many Microsoft sign-ins are in progress. Finish one, or wait until the codes expire (15 minutes)."}
	}
	m, err := s.sync.Microsoft(r.Context())
	if err != nil {
		return err
	}
	dc, err := m.StartDeviceCode(r.Context())
	if err != nil {
		return &problem{Status: http.StatusBadGateway, Title: "Microsoft sign-in failed", Detail: err.Error()}
	}
	fs := s.flowsMap()
	fs.mu.Lock()
	now := time.Now()
	for id, f := range fs.flows {
		if now.After(f.expires) {
			delete(fs.flows, id)
		}
	}
	id := store.NewID()
	fs.flows[id] = &oauthFlow{userID: p.User.ID, device: dc.DeviceCode, interval: time.Duration(dc.Interval) * time.Second,
		nextPoll: now.Add(time.Duration(dc.Interval) * time.Second), expires: now.Add(time.Duration(dc.ExpiresIn) * time.Second)}
	fs.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"flow_id": id, "user_code": dc.UserCode,
		"verification_uri": dc.VerificationURI, "expires_in": dc.ExpiresIn, "interval": dc.Interval})
	return nil
}

type pollRequest struct {
	FlowID string `json:"flow_id"`
}

func (s *Server) pollMicrosoft(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var req pollRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	fs := s.flowsMap()
	fs.mu.Lock()
	f, ok := fs.flows[req.FlowID]
	if !ok || f.userID != p.User.ID {
		fs.mu.Unlock()
		return notFound()
	}
	now := time.Now()
	switch {
	case f.token != nil:
		email := f.token.Email
		fs.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{"status": "done", "email": email})
		return nil
	case now.After(f.expires):
		delete(fs.flows, req.FlowID)
		fs.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{"status": "expired", "detail": "The code expired. Start the sign-in again."})
		return nil
	case now.Before(f.nextPoll):
		fs.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]string{"status": "pending"})
		return nil
	}
	f.nextPoll = now.Add(f.interval)
	device := f.device
	fs.mu.Unlock()

	m, err := s.sync.Microsoft(r.Context())
	if err != nil {
		return err
	}
	tok, err := m.PollDeviceCode(r.Context(), device)
	fs.mu.Lock()
	defer fs.mu.Unlock()
	switch {
	case errors.Is(err, oauth.ErrPending):
		writeJSON(w, http.StatusOK, map[string]string{"status": "pending"})
	case errors.Is(err, oauth.ErrSlowDown):
		f.interval += 5 * time.Second
		writeJSON(w, http.StatusOK, map[string]string{"status": "pending"})
	case err != nil:
		delete(fs.flows, req.FlowID)
		writeJSON(w, http.StatusOK, map[string]string{"status": "error", "detail": err.Error()})
	default:
		f.token = tok
		f.expires = time.Now().Add(15 * time.Minute) // time left to save the account
		writeJSON(w, http.StatusOK, map[string]string{"status": "done", "email": tok.Email})
	}
	return nil
}

// peekFlow returns a completed sign-in's token without consuming it.
func (s *Server) peekFlow(id, userID string) *oauth.Token {
	fs := s.flowsMap()
	fs.mu.Lock()
	defer fs.mu.Unlock()
	if f, ok := fs.flows[id]; ok && f.userID == userID && f.token != nil && time.Now().Before(f.expires) {
		return f.token
	}
	return nil
}

// takeFlow consumes a completed sign-in.
func (s *Server) takeFlow(id, userID string) (*oauth.Token, error) {
	tok := s.peekFlow(id, userID)
	if tok == nil {
		return nil, badRequest("oauth_flow_id", "Sign in with Microsoft first (the sign-in is valid for 15 minutes).")
	}
	fs := s.flowsMap()
	fs.mu.Lock()
	delete(fs.flows, id)
	fs.mu.Unlock()
	return tok, nil
}

func (s *Server) sealTokens(a *store.MailAccount, tok *oauth.Token) error {
	var err error
	if a.OAuthRefreshToken, err = s.settings.Sealer.Seal(tok.RefreshToken, mailsync.PasswordContext(a.ID, "oauth_refresh")); err != nil {
		return err
	}
	if a.OAuthAccessToken, err = s.settings.Sealer.Seal(tok.AccessToken, mailsync.PasswordContext(a.ID, "oauth_access")); err != nil {
		return err
	}
	exp := tok.Expires
	a.OAuthExpiresAt = &exp
	return nil
}
