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
	"strings"
	"sync"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/mailclient"
	"github.com/abnormisdictum/maildaemon/internal/mailparse"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

const (
	concurrency = 4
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

	allowLoopback bool // tests only
}

// New creates a worker.
func New(log *slog.Logger, st *store.Store, set *settings.Service) *Worker {
	return &Worker{log: log, store: st, settings: set, kick: make(chan struct{}, 1), sem: make(chan struct{}, concurrency)}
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
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		w.schedule(ctx)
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
	stats, err := w.sync(ctx, a)
	status := ""
	if err != nil {
		status = err.Error()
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
	w.log.Info("mail sync finished", "account", a.ID, "protocol", a.InProtocol, "new", stats.stored,
		"skipped", stats.skipped, "seconds", int(time.Since(start).Seconds()), "error", status)
}

type stats struct{ stored, skipped int }

func (w *Worker) sync(ctx context.Context, a store.MailAccount) (stats, error) {
	var st stats
	dialer, maxBytes, err := w.Policy(ctx)
	if err != nil {
		return st, err
	}
	pass, err := w.settings.Sealer.Open(a.InPassword, PasswordContext(a.ID, "in"))
	if err != nil {
		return st, errors.New("stored password cannot be decrypted; enter it again")
	}
	ep := mailclient.Endpoint{Host: a.InHost, Port: a.InPort, Security: a.InSecurity, Username: a.InUsername, Password: pass}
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

func skipMailbox(attrs []string) bool {
	for _, a := range attrs {
		switch strings.ToLower(a) {
		case `\noselect`, `\nonexistent`, `\all`: // \All (e.g. Gmail "All Mail") only duplicates other folders
			return true
		}
	}
	return false
}

func (w *Worker) syncIMAP(ctx context.Context, a store.MailAccount, d mailclient.Dialer, ep mailclient.Endpoint, maxBytes int64) (stats, error) {
	var st stats
	c, err := mailclient.DialIMAP(ctx, d, ep, maxBytes)
	if err != nil {
		return st, fmt.Errorf("IMAP: %w", err)
	}
	defer c.Close()
	if err := c.Login(ep.Username, ep.Password); err != nil {
		return st, fmt.Errorf("IMAP: %w", err)
	}
	boxes, err := c.List()
	if err != nil {
		return st, fmt.Errorf("IMAP: cannot list folders: %w", err)
	}
	var problems []string
	for _, b := range boxes {
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		if skipMailbox(b.Attributes) {
			continue
		}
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

// isConnErr reports errors after which the connection cannot be reused.
func isConnErr(err error) bool {
	return errors.Is(err, mailclient.ErrTooLarge) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "i/o timeout") ||
		strings.Contains(err.Error(), "connection") || strings.Contains(err.Error(), "EOF")
}

func (w *Worker) syncFolder(ctx context.Context, a store.MailAccount, c *mailclient.IMAP, mb *store.Mailbox, maxBytes int64, st *stats) error {
	status, err := c.Examine(mb.RemoteName)
	if err != nil {
		return err
	}
	lastUID := mb.LastUID
	adopt := false
	if mb.UIDValidity != 0 && status.UIDValidity != mb.UIDValidity {
		// UIDs were reset on the server: forget them, keep the messages, and
		// match re-downloaded copies by content instead of storing duplicates.
		if err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error { return tx.ClearUIDs(mb.ID) }); err != nil {
			return err
		}
		lastUID, adopt = 0, true
	}
	save := func(uid int64) error {
		lastUID = max(lastUID, uid)
		return w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
			return tx.SetMailboxState(mb.ID, status.UIDValidity, lastUID)
		})
	}
	if status.Exists == 0 || (status.UIDNext > 0 && status.UIDNext <= lastUID+1) {
		return save(lastUID)
	}
	uids, err := c.UIDsFrom(lastUID + 1)
	if err != nil {
		return err
	}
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
				if adopt {
					if ok, err := tx.AdoptBySHA(mb.ID, sha(raw), uid); err != nil || ok {
						return err
					}
				}
				if ok, err := tx.HasUID(mb.ID, uid); err != nil || ok {
					return err
				}
				_, err := tx.StoreMessage(store.NewMessage{TenantID: a.TenantID, UserID: a.UserID, AccountID: a.ID,
					MailboxID: mb.ID, RemoteUID: &uidCopy, InternalDate: m.InternalDate, Flags: m.Flags,
					Seen: hasFlag(m.Flags, `\Seen`)}, parsed)
				if err == nil {
					st.stored++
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
	return save(lastUID)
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
	var st stats
	c, err := mailclient.DialPOP3(ctx, d, ep)
	if err != nil {
		return st, fmt.Errorf("POP3: %w", err)
	}
	defer c.Close()
	if err := c.Login(ep.Username, ep.Password); err != nil {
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
		if err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
			_, err := tx.StoreMessage(store.NewMessage{TenantID: a.TenantID, UserID: a.UserID, AccountID: a.ID,
				MailboxID: mb.ID, POP3UIDL: &uidl}, parsed)
			return err
		}); err != nil {
			return st, fmt.Errorf("storing message %s: %w", uidl, err)
		}
		st.stored++
	}
	return st, nil
}
