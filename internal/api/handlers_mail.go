package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/mailclient"
	"github.com/abnormisdictum/maildaemon/internal/mailparse"
	"github.com/abnormisdictum/maildaemon/internal/mailsync"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Mail endpoints. They run in the signed-in user's own scope, so row-level
// security limits them to that user's accounts and messages.

func mailScope(p *principal) (store.Scope, error) {
	if p.User.Role == store.RolePlatformAdmin {
		return store.Scope{}, forbidden("Platform administrators have no mailbox. Sign in with an organization account to use mail.")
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
	AccountID           string  `json:"account_id"` // test only: use this account's stored passwords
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
	if inPass == nil {
		return badRequest("in_password", "Enter the password for the incoming server.")
	}
	empty := ""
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
	var a *store.MailAccount
	err := s.withMail(r, func(tx *store.Tx) error {
		var err error
		if a, err = tx.MailAccountByID(r.PathValue("id")); err != nil {
			return err
		}
		inPass, smtpPass, err := req.apply(a)
		if err != nil {
			return err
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
	if (inPass == nil || smtpPass == nil) && req.AccountID != "" {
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
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		ep := mailclient.Endpoint{Host: a.InHost, Port: a.InPort, Security: a.InSecurity, Username: a.InUsername, Password: str(inPass)}
		in = checkIncoming(ctx, dialer, ep, a.InProtocol, maxBytes)
	}()
	go func() {
		defer wg.Done()
		ep := mailclient.Endpoint{Host: a.SMTPHost, Port: a.SMTPPort, Security: a.SMTPSecurity, Username: a.SMTPUsername, Password: str(smtpPass)}
		if err := mailclient.TestSMTP(ctx, dialer, ep); err != nil {
			out = checkResult{Detail: err.Error()}
		} else {
			out = checkResult{OK: true, Detail: "Connected and signed in."}
		}
	}()
	wg.Wait()
	writeJSON(w, http.StatusOK, map[string]checkResult{"incoming": in, "smtp": out})
	return nil
}

func checkIncoming(ctx context.Context, d mailclient.Dialer, ep mailclient.Endpoint, protocol string, maxBytes int64) checkResult {
	if protocol == "pop3" {
		c, err := mailclient.DialPOP3(ctx, d, ep)
		if err != nil {
			return checkResult{Detail: err.Error()}
		}
		defer c.Close()
		if err := c.Login(ep.Username, ep.Password); err != nil {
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
	if err := c.Login(ep.Username, ep.Password); err != nil {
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

func (s *Server) listMessages(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	q := r.URL.Query()
	var before *time.Time
	var beforeID string
	if c := q.Get("before"); c != "" {
		ts, id, ok := strings.Cut(c, "_")
		t, err := time.Parse(time.RFC3339Nano, ts)
		if !ok || err != nil {
			return badRequest("before", "Invalid cursor.")
		}
		before, beforeID = &t, id
	}
	limit := 50
	var list []store.MessageSummary
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		list, err = tx.ListMessages(p.User.ID, q.Get("mailbox"), strings.TrimSpace(q.Get("q")), before, beforeID, limit)
		return err
	}); err != nil {
		return err
	}
	next := ""
	if len(list) == limit {
		last := list[len(list)-1]
		next = last.SortDate.Format(time.RFC3339Nano) + "_" + last.ID
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": list, "next": next})
	return nil
}

func (s *Server) getMessage(w http.ResponseWriter, r *http.Request) error {
	var d *store.MessageDetail
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		d, err = tx.MessageByID(r.PathValue("id"))
		return err
	}); err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, d)
	return nil
}

type updateMessageRequest struct {
	Seen bool `json:"seen"`
}

func (s *Server) updateMessage(w http.ResponseWriter, r *http.Request) error {
	var req updateMessageRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if err := s.withMail(r, func(tx *store.Tx) error { return tx.SetSeen(r.PathValue("id"), req.Seen) }); err != nil {
		return err
	}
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
	pass, err := s.settings.Sealer.Open(acct.SMTPPassword, mailsync.PasswordContext(acct.ID, "smtp"))
	if err != nil {
		return badRequest("", "The stored SMTP password cannot be decrypted. Edit the account and enter it again.")
	}
	dialer, _, err := s.sync.Policy(r.Context())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	ep := mailclient.Endpoint{Host: acct.SMTPHost, Port: acct.SMTPPort, Security: acct.SMTPSecurity, Username: acct.SMTPUsername, Password: pass}
	if err := mailclient.Send(ctx, dialer, ep, acct.Email, rcpts, raw); err != nil {
		return &problem{Status: http.StatusBadGateway, Title: "Not sent", Detail: "The message was not sent: " + err.Error()}
	}

	// Keep a copy of exactly what was sent.
	var id string
	err = s.withMail(r, func(tx *store.Tx) error {
		mb := store.Mailbox{AccountID: acct.ID, RemoteName: "maildaemon:sent", Name: "Sent from MailDaemon",
			Role: "sent", Local: true, Attributes: []string{}}
		if err := tx.UpsertMailbox(p.User.TenantID, p.User.ID, &mb); err != nil {
			return err
		}
		now := time.Now().UTC()
		var err error
		id, err = tx.StoreMessage(store.NewMessage{TenantID: p.User.TenantID, UserID: p.User.ID, AccountID: acct.ID,
			MailboxID: mb.ID, InternalDate: &now, Seen: true}, mailparse.Parse(raw))
		return err
	})
	if err != nil {
		s.log.Error("message sent but the copy could not be stored", "err", err)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "warning": "Sent, but the copy could not be saved."})
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
	return nil
}
