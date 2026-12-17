// Package mailsync downloads mail from users' accounts in the background.
//
// It only ever reads from servers: IMAP mailboxes are opened read-only and
// messages fetched with BODY.PEEK (so they stay unread on the server), and
// POP3 messages are never deleted. Messages removed from the server are kept
// in MailDaemon.
package mailsync

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/activity"
	"github.com/abnormisdictum/maildaemon/internal/mailclient"
	"github.com/abnormisdictum/maildaemon/internal/mailparse"
	"github.com/abnormisdictum/maildaemon/internal/oauth"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

const (
	concurrency = 8 // accounts syncing at once; a slow account must not hold up the others' notifications
	syncTimeout = 30 * time.Minute
	fetchChunk  = 100
)

// Worker runs account syncs.
type Worker struct {
	log      *slog.Logger
	store    *store.Store
	settings *settings.Service
	kick     chan struct{}
	running  sync.Map // account id -> struct{}
	sem      chan struct{}
	tokens   sync.Map // account id -> *sync.Mutex, serializes token refreshes

	idleMu   sync.Mutex
	watchers map[string]*watcher // account id -> its open IDLE connections (idle.go)
	again    sync.Map            // account id -> struct{}: changed while a sync ran
	flagsAt  sync.Map            // mailbox id -> time of its last full flag refresh (servers without CONDSTORE)

	// Activity, if set, shows what the worker does to admins.
	Activity *activity.Board

	// MicrosoftAuthority overrides the Microsoft login URL (tests only).
	MicrosoftAuthority string

	// OnStored, if set, is called with the messages a sync stored (in
	// batches), before OnNewMail. Rules run here.
	OnStored func(ctx context.Context, a store.MailAccount, ids []string)
	// OnNewMail, if set, is called after a sync stored new messages.
	OnNewMail func()
	// OnChanged, if set, is called after a sync that stored messages or
	// copied changes (read state, stars) from the server.
	OnChanged func(a store.MailAccount)

	allowLoopback bool // tests only
}

// New creates a worker.
func New(log *slog.Logger, st *store.Store, set *settings.Service) *Worker {
	return &Worker{log: log, store: st, settings: set, kick: make(chan struct{}, 1), sem: make(chan struct{}, concurrency),
		watchers: map[string]*watcher{}}
}

// Kick asks the worker to look for due accounts now.
func (w *Worker) Kick() {
	select {
	case w.kick <- struct{}{}:
	default:
	}
}

// Run schedules syncs until ctx ends.
func (w *Worker) Run(ctx context.Context) {
	w.announceMissed(ctx)
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		w.schedule(ctx)
		w.reconcileIdle(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-w.kick:
		}
	}
}

func (w *Worker) schedule(ctx context.Context) {
	var due []store.MailAccount
	if err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		due, err = tx.DueMailAccounts()
		return err
	}); err != nil {
		w.log.Warn("cannot list accounts to sync", "err", err)
		return
	}
	for _, a := range due {
		if _, busy := w.running.LoadOrStore(a.ID, struct{}{}); busy {
			continue
		}
		go func(a store.MailAccount) {
			defer w.running.Delete(a.ID)
			select {
			case w.sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-w.sem }()
			w.syncAccount(ctx, a)
		}(a)
	}
}

// Policy returns the dialer and size limit from the platform settings.
func (w *Worker) Policy(ctx context.Context) (mailclient.Dialer, int64, error) {
	var allow bool
	var mb int
	err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		if allow, err = w.settings.Bool(tx, settings.Platform, "", "mail.allow_private_hosts"); err != nil {
			return err
		}
		mb, err = w.settings.Int(tx, settings.Platform, "", "mail.max_message_mb")
		return err
	})
	return mailclient.Dialer{AllowPrivate: allow, AllowLoopback: w.allowLoopback}, int64(mb) << 20, err
}

func (w *Worker) syncAccount(ctx context.Context, a store.MailAccount) {
	ctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	start := time.Now()
	w.show(a, activity.Running, "", nil, "")
	stats, err := w.sync(ctx, a)
	status := ""
	if err != nil {
		status = err.Error()
		if !stats.opsTried && ctx.Err() == nil {
			// The changes could not even be tried: count it as a failed
			// attempt, so they are retried on the same schedule.
			if err := w.store.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error {
				return tx.FailDueOps(a.ID, status)
			}); err != nil {
				w.log.Warn("cannot record failed changes", "account", a.ID, "err", err)
			}
		}
	}
	if stats.skipped > 0 {
		status = strings.TrimSpace(fmt.Sprintf("%s Skipped %d message(s) larger than the download limit.", status, stats.skipped))
	}
	if ctx.Err() == nil || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		if err := w.store.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error {
			return tx.FinishSync(a.ID, status)
		}); err != nil {
			w.log.Warn("cannot record sync result", "account", a.ID, "err", err)
		}
	}
	if err != nil && ctx.Err() == nil {
		w.show(a, activity.Failed, "", nil, err.Error())
	} else {
		w.Activity.Remove("sync:" + a.ID)
	}
	w.announce(ctx, a, stats.ids[stats.announced:], start)
	if stats.stored > 0 && w.OnNewMail != nil {
		w.OnNewMail()
	}
	if (stats.stored > 0 || stats.flags) && w.OnChanged != nil {
		w.OnChanged(a)
	}
	w.followUp(a.ID)
	if _, changed := w.again.LoadAndDelete(a.ID); changed {
		// The server reported more while this sync ran.
		w.requestAgain(a.ID)
	}
	w.log.Info("mail sync finished", "account", a.ID, "protocol", a.InProtocol, "new", stats.stored,
		"skipped", stats.skipped, "seconds", int(time.Since(start).Seconds()), "error", status)
}

// show reports the account's sync on the activity board: running (with the
// folder it is at and how far it is) or failed.
func (w *Worker) show(a store.MailAccount, status, step string, pct *int, errText string) {
	detail := a.Email
	if step != "" {
		detail += ", " + step
	}
	w.Activity.Set(activity.Item{ID: "sync:" + a.ID, Name: "Mail sync", Detail: detail, Status: status, Pct: pct, Error: errText, Tenant: a.TenantID})
}

// followUp makes sure the account runs again when its next queued change is
// due soon: changes made while it ran, and quick retries of failed ones,
// which the 30-second schedule would otherwise delay.
func (w *Worker) followUp(accountID string) {
	var at *time.Time
	if err := w.store.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) (err error) {
		at, err = tx.NextOpAt(accountID)
		return err
	}); err != nil || at == nil {
		return
	}
	if d := time.Until(*at); d < 30*time.Second {
		time.AfterFunc(max(d, 0)+100*time.Millisecond, w.Kick)
	}
}

type stats struct {
	opsTried        bool // the queued changes were tried (the connection worked)
	stored, skipped int
	flags           bool     // read state and stars were copied from the server
	ids             []string // stored messages
	announced       int      // how many of ids rules and notifications have been told about
	started         time.Time
}

// flushStored tells rules and notifications about the messages stored since
// the last time, at once: a folder's new mail does not wait for the sync of
// the folders after it.
func (w *Worker) flushStored(ctx context.Context, a store.MailAccount, st *stats) {
	ids := st.ids[st.announced:]
	st.announced = len(st.ids)
	w.announce(ctx, a, ids, st.started)
}

func (w *Worker) announce(ctx context.Context, a store.MailAccount, ids []string, since time.Time) {
	if w.OnStored == nil || len(ids) == 0 {
		return
	}
	w.log.Info("new mail announced", "account", a.ID, "new", len(ids), "seconds_into_sync", time.Since(since).Seconds())
	for len(ids) > 0 {
		n := min(500, len(ids))
		w.OnStored(context.WithoutCancel(ctx), a, ids[:n])
		w.markAnnounced(ids[:n])
		ids = ids[n:]
	}
}

func (w *Worker) markAnnounced(ids []string) {
	if err := w.store.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error { return tx.MarkAnnounced(ids) }); err != nil {
		w.log.Warn("cannot record announced mail", "err", err)
	}
}

// announceMissed announces mail that was stored but not announced because
// the server stopped in between.
func (w *Worker) announceMissed(ctx context.Context) {
	var missed map[string][]string
	if err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		missed, err = tx.UnannouncedMail()
		return err
	}); err != nil {
		w.log.Warn("cannot look for unannounced mail", "err", err)
		return
	}
	for id, ids := range missed {
		var a *store.MailAccount
		if err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
			a, err = tx.MailAccountByID(id)
			return err
		}); err != nil {
			continue
		}
		w.announce(ctx, *a, ids, time.Now())
	}
}

// Microsoft returns the Microsoft app registration from the platform settings.
func (w *Worker) Microsoft(ctx context.Context) (oauth.Microsoft, error) {
	m := oauth.Microsoft{Authority: w.MicrosoftAuthority}
	err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		if m.ClientID, err = w.settings.Str(tx, settings.Platform, "", "microsoft.client_id"); err != nil {
			return err
		}
		m.Tenant, err = w.settings.Str(tx, settings.Platform, "", "microsoft.tenant")
		return err
	})
	return m, err
}

// Endpoints returns the incoming and outgoing endpoints of an account with
// decrypted passwords, or with a fresh Microsoft access token.
func (w *Worker) Endpoints(ctx context.Context, a *store.MailAccount) (in, out mailclient.Endpoint, err error) {
	in = mailclient.Endpoint{Host: a.InHost, Port: a.InPort, Security: a.InSecurity, Username: a.InUsername}
	out = mailclient.Endpoint{Host: a.SMTPHost, Port: a.SMTPPort, Security: a.SMTPSecurity, Username: a.SMTPUsername}
	if a.AuthMethod == "oauth_microsoft" {
		token, err := w.accessToken(ctx, a.ID)
		if err != nil {
			return in, out, err
		}
		in.OAuthToken, out.OAuthToken, out.Username = token, token, a.InUsername
		return in, out, nil
	}
	if in.Password, err = w.settings.Sealer.Open(a.InPassword, PasswordContext(a.ID, "in")); err != nil {
		return in, out, errors.New("the stored incoming password cannot be decrypted; edit the account and enter it again")
	}
	if a.SMTPPassword != "" {
		if out.Password, err = w.settings.Sealer.Open(a.SMTPPassword, PasswordContext(a.ID, "smtp")); err != nil {
			return in, out, errors.New("the stored SMTP password cannot be decrypted; edit the account and enter it again")
		}
	}
	return in, out, nil
}

// accessToken returns a valid Microsoft access token, refreshing it when it
// expires within two minutes. Refreshed tokens are stored encrypted.
func (w *Worker) accessToken(ctx context.Context, accountID string) (string, error) {
	mu, _ := w.tokens.LoadOrStore(accountID, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()

	var a *store.MailAccount
	if err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		a, err = tx.MailAccountByID(accountID)
		return err
	}); err != nil {
		return "", err
	}
	sealer := w.settings.Sealer
	if a.OAuthExpiresAt != nil && time.Until(*a.OAuthExpiresAt) > 2*time.Minute && a.OAuthAccessToken != "" {
		if tok, err := sealer.Open(a.OAuthAccessToken, PasswordContext(a.ID, "oauth_access")); err == nil {
			return tok, nil
		}
	}
	refresh, err := sealer.Open(a.OAuthRefreshToken, PasswordContext(a.ID, "oauth_refresh"))
	if err != nil {
		return "", errors.New("the stored Microsoft sign-in cannot be decrypted; edit the account and sign in again")
	}
	m, err := w.Microsoft(ctx)
	if err != nil {
		return "", err
	}
	tok, err := m.Refresh(ctx, refresh)
	if err != nil {
		return "", err
	}
	return tok.AccessToken, w.SaveTokens(ctx, a.ID, tok)
}

// SignInNames refreshes an account's Microsoft token to learn which
// addresses its sign-in is for (the ID token comes with every refresh).
func (w *Worker) SignInNames(ctx context.Context, accountID string) ([]string, error) {
	mu, _ := w.tokens.LoadOrStore(accountID, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	var a *store.MailAccount
	if err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		a, err = tx.MailAccountByID(accountID)
		return err
	}); err != nil {
		return nil, err
	}
	refresh, err := w.settings.Sealer.Open(a.OAuthRefreshToken, PasswordContext(a.ID, "oauth_refresh"))
	if err != nil {
		return nil, err
	}
	m, err := w.Microsoft(ctx)
	if err != nil {
		return nil, err
	}
	tok, err := m.Refresh(ctx, refresh)
	if err != nil {
		return nil, err
	}
	return tok.Names, w.SaveTokens(ctx, a.ID, tok)
}

// microsoftMailbox handles Outlook refusing an account's Microsoft token.
// Outlook opens a mailbox only under its own address, so if the sign-in is
// for another of the account's addresses that Outlook accepts, the account
// switches to it. Otherwise the error says what the refusal means.
func (w *Worker) microsoftMailbox(ctx context.Context, a store.MailAccount, d mailclient.Dialer, ep mailclient.Endpoint, maxBytes int64, refused error) (*mailclient.IMAP, error) {
	names, nerr := w.SignInNames(ctx, a.ID)
	if nerr != nil {
		w.log.Warn("cannot learn the Microsoft sign-in's addresses", "account", a.ID, "err", nerr)
	}
	matches := false
	for _, n := range names {
		if strings.EqualFold(n, ep.Username) {
			matches = true
			continue
		}
		e := ep
		e.Username = n
		c, err := mailclient.DialIMAP(ctx, d, e, maxBytes)
		if err != nil {
			break
		}
		if err := c.Authenticate(e); err != nil {
			c.Close()
			continue
		}
		if err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error { return tx.SetMicrosoftUsername(a.ID, n) }); err != nil {
			c.Close()
			return nil, err
		}
		w.log.Info("Microsoft account switched to the mailbox's address", "account", a.ID, "username", n)
		return c, nil
	}
	return nil, fmt.Errorf("IMAP: %s %s", strings.TrimSuffix(refused.Error(), "."), microsoftAdvice(ep.Username, names, matches, refused))
}

// microsoftAdvice says what Outlook's refusal means for this account.
func microsoftAdvice(username string, names []string, matches bool, refused error) string {
	imapOn := "For Outlook.com, Hotmail and Live mailboxes IMAP is off until you turn it on: in Outlook on the web open Settings → Mail → Forwarding and IMAP, " +
		"turn on “Let devices and apps use IMAP” and Save. For a work or school mailbox, the organization's administrator must allow IMAP."
	accepted := strings.Contains(refused.Error(), "authenticated but not connected")
	switch {
	case matches && accepted:
		return "— Microsoft accepted the sign-in for " + username + ", but Outlook will not open that mailbox over IMAP. " + imapOn
	case matches:
		return "— Outlook refused the sign-in for " + username + ". " + imapOn + " If it is on, edit the account and sign in with Microsoft again."
	case len(names) > 0:
		return "— this account's Microsoft sign-in is for " + strings.Join(names, " / ") + ", not " + username +
			", and Outlook opened no mailbox under either. If " + username + " is the mailbox you want, edit the account and sign in with Microsoft again, " +
			"in a private browser window so that it does not reuse the account already signed in, and choose " + username + ". " + imapOn
	default:
		return "— Outlook refuses the sign-in when IMAP is off for the mailbox, when the username is not the mailbox's address, " +
			"or when the Microsoft sign-in was for another account. " + imapOn + " Edit the account and test it to find out which."
	}
}

// SaveTokens stores a Microsoft token pair encrypted.
func (w *Worker) SaveTokens(ctx context.Context, accountID string, tok *oauth.Token) error {
	refresh, err := w.settings.Sealer.Seal(tok.RefreshToken, PasswordContext(accountID, "oauth_refresh"))
	if err != nil {
		return err
	}
	access, err := w.settings.Sealer.Seal(tok.AccessToken, PasswordContext(accountID, "oauth_access"))
	if err != nil {
		return err
	}
	return w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		return tx.SetOAuthTokens(accountID, refresh, access, tok.Expires)
	})
}

func (w *Worker) sync(ctx context.Context, a store.MailAccount) (stats, error) {
	var st stats
	dialer, maxBytes, err := w.Policy(ctx)
	if err != nil {
		return st, err
	}
	ep, _, err := w.Endpoints(ctx, &a)
	if err != nil {
		return st, err
	}
	if a.InProtocol == "pop3" {
		return w.syncPOP3(ctx, a, dialer, ep, maxBytes)
	}
	return w.syncIMAP(ctx, a, dialer, ep, maxBytes)
}

// PasswordContext binds a sealed account password to its account and use.
func PasswordContext(accountID, which string) string { return "mail:" + accountID + ":" + which }

// ---- IMAP ----

func mailboxRole(name string, attrs []string) string {
	if strings.EqualFold(name, "INBOX") {
		return "inbox"
	}
	for _, a := range attrs {
		switch strings.ToLower(a) {
		case `\sent`:
			return "sent"
		case `\drafts`:
			return "drafts"
		case `\trash`:
			return "trash"
		case `\junk`:
			return "junk"
		case `\archive`:
			return "archive"
		}
	}
	return ""
}

// skipMailbox reports folders that cannot hold messages.
func skipMailbox(attrs []string) bool {
	for _, a := range attrs {
		switch strings.ToLower(a) {
		case `\noselect`, `\nonexistent`:
			return true
		}
	}
	return false
}

// isAllMail reports a folder holding every message of the account (\All,
// such as Gmail's "All Mail"). It is synced so that messages in no other
// folder (archived ones) are backed up too, but copies of messages already
// stored from another folder are not stored twice.
func isAllMail(attrs []string) bool {
	for _, a := range attrs {
		if strings.EqualFold(a, `\all`) {
			return true
		}
	}
	return false
}

func (w *Worker) syncIMAP(ctx context.Context, a store.MailAccount, d mailclient.Dialer, ep mailclient.Endpoint, maxBytes int64) (stats, error) {
	st := stats{started: time.Now()}
	c, err := mailclient.DialIMAP(ctx, d, ep, maxBytes)
	if err != nil {
		return st, fmt.Errorf("IMAP: %w", err)
	}
	defer func() { c.Close() }()
	if err := c.Authenticate(ep); err != nil {
		if ep.OAuthToken == "" {
			return st, fmt.Errorf("IMAP: %w", err)
		}
		other, err := w.microsoftMailbox(ctx, a, d, ep, maxBytes, err)
		if err != nil {
			return st, err
		}
		c.Close()
		c = other
	}
	if err := w.applyIMAPOps(ctx, a, c); err != nil {
		return st, fmt.Errorf("IMAP: applying your changes: %w", err)
	}
	st.opsTried = true
	boxes, err := c.List()
	if err != nil {
		return st, fmt.Errorf("IMAP: cannot list folders: %w", err)
	}
	sort.SliceStable(boxes, func(i, j int) bool { return syncRank(boxes[i]) < syncRank(boxes[j]) })
	var problems []string
	for i, b := range boxes {
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		if skipMailbox(b.Attributes) {
			continue
		}
		w.show(a, activity.Running, mailclient.DecodeMailboxName(b.Name), activity.Percent(i, len(boxes)), "")
		mb := store.Mailbox{AccountID: a.ID, RemoteName: b.Name, Name: mailclient.DecodeMailboxName(b.Name),
			Delimiter: b.Delimiter, Attributes: b.Attributes, Role: mailboxRole(b.Name, b.Attributes)}
		if mb.Attributes == nil {
			mb.Attributes = []string{}
		}
		if err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
			return tx.UpsertMailbox(a.TenantID, a.UserID, &mb)
		}); err != nil {
			return st, err
		}
		if err := w.syncFolder(ctx, a, c, &mb, maxBytes, &st); err != nil {
			if isConnErr(err) {
				return st, fmt.Errorf("IMAP folder %s: %w", mb.Name, err)
			}
			problems = append(problems, fmt.Sprintf("%s: %v", mb.Name, err))
		}
	}
	if len(problems) > 0 {
		return st, fmt.Errorf("IMAP: some folders failed: %s", strings.Join(problems, "; "))
	}
	return st, nil
}

// syncRank is the order folders are synced in: the inbox first, where mail
// people wait for arrives, and All Mail last, so that its copies of
// messages in other folders are recognized and only messages in no other
// folder are stored from it.
func syncRank(b mailclient.ImapMailbox) int {
	switch {
	case mailboxRole(b.Name, b.Attributes) == "inbox":
		return 0
	case isAllMail(b.Attributes):
		return 2
	}
	return 1
}

// isConnErr reports errors after which the connection cannot be reused.
func isConnErr(err error) bool {
	return errors.Is(err, mailclient.ErrTooLarge) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "i/o timeout") ||
		strings.Contains(err.Error(), "connection") || strings.Contains(err.Error(), "EOF")
}

func (w *Worker) syncFolder(ctx context.Context, a store.MailAccount, c *mailclient.IMAP, mb *store.Mailbox, maxBytes int64, st *stats) error {
	status, save, err := w.syncNewMail(ctx, a, c, mb, maxBytes, st)
	if err != nil || status.Exists == 0 {
		return err
	}
	if err := w.refreshFlags(ctx, c, mb, status, st); err != nil {
		return err
	}
	return save(0)
}

// syncNewMail opens a folder, stores its new messages and announces them at
// once: the flag refresh that follows can take long in a big folder. It
// returns the folder's status and a function that saves its position.
func (w *Worker) syncNewMail(ctx context.Context, a store.MailAccount, c *mailclient.IMAP, mb *store.Mailbox,
	maxBytes int64, st *stats) (*mailclient.MailboxStatus, func(uid int64) error, error) {
	status, err := c.Examine(mb.RemoteName)
	if err != nil {
		return status, nil, err
	}
	lastUID := mb.LastUID
	if mb.UIDValidity != 0 && status.UIDValidity != mb.UIDValidity {
		// UIDs were reset on the server: forget them, keep the messages, and
		// match re-downloaded copies by content instead of storing duplicates.
		if err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error { return tx.ClearUIDs(mb.ID) }); err != nil {
			return status, nil, err
		}
		lastUID = 0
	}
	save := func(uid int64) error {
		lastUID = max(lastUID, uid)
		return w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
			return tx.SetMailboxState(mb.ID, status.UIDValidity, lastUID)
		})
	}
	if status.Exists == 0 {
		return status, save, save(0)
	}
	if status.UIDNext == 0 || status.UIDNext > lastUID+1 {
		uids, err := c.UIDsFrom(lastUID + 1)
		if err != nil {
			return status, save, err
		}
		if err := w.fetchNew(ctx, a, c, mb, uids, maxBytes, st, save); err != nil {
			return status, save, err
		}
		w.flushStored(ctx, a, st)
	}
	return status, save, nil
}

// fetchNew downloads and stores the messages with these UIDs, in chunks,
// saving the folder's position after each.
func (w *Worker) fetchNew(ctx context.Context, a store.MailAccount, c *mailclient.IMAP, mb *store.Mailbox, uids []int64,
	maxBytes int64, st *stats, save func(uid int64) error) error {
	for len(uids) > 0 {
		chunk := uids[:min(fetchChunk, len(uids))]
		uids = uids[len(chunk):]
		meta, err := c.FetchMeta(chunk)
		if err != nil {
			return err
		}
		for _, uid := range chunk {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			m := meta[uid]
			if m == nil { // deleted on the server meanwhile
				continue
			}
			if maxBytes > 0 && m.Size > maxBytes {
				st.skipped++
				if err := save(uid); err != nil {
					return err
				}
				continue
			}
			raw, err := c.FetchRaw(uid)
			if err != nil {
				return err
			}
			parsed := mailparse.Parse(raw)
			uidCopy := uid
			err = w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
				if ok, err := tx.HasUID(mb.ID, uid); err != nil || ok {
					return err
				}
				// A copy MailDaemon already holds (moved, uploaded, or from before a UIDVALIDITY reset).
				if ok, err := tx.AdoptBySHA(mb.ID, sha(raw), uid); err != nil || ok {
					return err
				}
				// Deleted in MailDaemon: do not download it again.
				if ok, err := tx.Tombstoned(a.ID, sha(raw)); err != nil || ok {
					return err
				}
				// All Mail: already backed up from another folder.
				if isAllMail(mb.Attributes) {
					if ok, err := tx.HasSHAElsewhere(a.ID, mb.ID, sha(raw)); err != nil || ok {
						return err
					}
				}
				id, err := tx.StoreMessage(store.NewMessage{TenantID: a.TenantID, UserID: a.UserID, AccountID: a.ID,
					MailboxID: mb.ID, RemoteUID: &uidCopy, InternalDate: m.InternalDate, Flags: m.Flags,
					Seen: hasFlag(m.Flags, `\Seen`)}, parsed)
				if err == nil {
					st.stored++
					st.ids = append(st.ids, id)
				}
				return err
			})
			if err != nil {
				return fmt.Errorf("storing UID %d: %w", uid, err)
			}
			if err := save(uid); err != nil {
				return err
			}
		}
	}
	return nil
}

func sha(b []byte) []byte {
	s := sha256.Sum256(b)
	return s[:]
}

func hasFlag(flags []string, f string) bool {
	for _, x := range flags {
		if strings.EqualFold(x, f) {
			return true
		}
	}
	return false
}

// ---- POP3 ----

func (w *Worker) syncPOP3(ctx context.Context, a store.MailAccount, d mailclient.Dialer, ep mailclient.Endpoint, maxBytes int64) (stats, error) {
	st := stats{started: time.Now()}
	c, err := mailclient.DialPOP3(ctx, d, ep)
	if err != nil {
		return st, fmt.Errorf("POP3: %w", err)
	}
	defer c.Close()
	if err := c.Authenticate(ep); err != nil {
		return st, fmt.Errorf("POP3: %w", err)
	}
	mb := store.Mailbox{AccountID: a.ID, RemoteName: "INBOX", Name: "Inbox", Role: "inbox", Attributes: []string{}}
	var known map[string]bool
	if err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		if err := tx.UpsertMailbox(a.TenantID, a.UserID, &mb); err != nil {
			return err
		}
		known, err = tx.KnownUIDLs(mb.ID)
		return err
	}); err != nil {
		return st, err
	}
	list, err := c.UIDL()
	if err != nil {
		return st, fmt.Errorf("POP3: %w", err)
	}
	if err := w.applyPOP3Ops(ctx, a, c, list); err != nil {
		return st, fmt.Errorf("POP3: applying your changes: %w", err)
	}
	st.opsTried = true
	for _, m := range list {
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		if known[m.UIDL] {
			continue
		}
		size, err := c.Size(m.Number)
		if err != nil {
			return st, fmt.Errorf("POP3: %w", err)
		}
		if maxBytes > 0 && size > maxBytes {
			st.skipped++
			continue
		}
		raw, err := c.Retr(m.Number, maxBytes)
		if err != nil {
			return st, fmt.Errorf("POP3: downloading message %d: %w", m.Number, err)
		}
		uidl := m.UIDL
		parsed := mailparse.Parse(raw)
		var id string
		if err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
			id, err = tx.StoreMessage(store.NewMessage{TenantID: a.TenantID, UserID: a.UserID, AccountID: a.ID,
				MailboxID: mb.ID, POP3UIDL: &uidl}, parsed)
			return err
		}); err != nil {
			return st, fmt.Errorf("storing message %s: %w", uidl, err)
		}
		st.stored++
		st.ids = append(st.ids, id)
	}
	return st, nil
}
