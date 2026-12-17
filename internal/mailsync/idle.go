package mailsync

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/mailclient"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Instant delivery. For IMAP accounts MailDaemon keeps a connection open in
// the inbox, or in every folder, and the server announces new mail at once
// (IMAP IDLE, RFC 2177). The connection only listens: when the server
// reports a change, the account is synced as if its schedule had come, so
// storing, rules and notifications work as for any sync. The schedule keeps
// running as a safety net.
const (
	idleRenew       = 25 * time.Minute // servers drop connections idle for about 30 minutes
	idleReadTimeout = idleRenew + 5*time.Minute
	idleSettle      = 2 * time.Second // changes that come in a burst make one sync
	maxIdleFolders  = 10              // providers allow about 10 to 15 connections per mailbox
	folderRefresh   = 15 * time.Minute
	maxBackoff      = 10 * time.Minute
)

// errNoIdle ends the watching of an account whose server cannot IDLE.
var errNoIdle = errors.New("the server does not support IDLE, so mail arrives on the schedule")

type watcher struct {
	cancel context.CancelFunc
	key    string

	mu      sync.Mutex
	folders map[string]string // folder -> state: "watching", or why not
	note    string            // about the folders as a whole
}

func (ws *watcher) set(folder, state string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	ws.folders[folder] = state
}

func (ws *watcher) drop(folder string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	delete(ws.folders, folder)
}

// IdleStatus says in words whether an account's mail arrives instantly, for
// the account's settings. It is "" when the account is not watched.
func (w *Worker) IdleStatus(accountID string) string {
	w.idleMu.Lock()
	ws := w.watchers[accountID]
	w.idleMu.Unlock()
	if ws == nil {
		return ""
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if len(ws.folders) == 0 {
		return strings.TrimSpace("Connecting. " + ws.note)
	}
	watching, problem := 0, ""
	names := make([]string, 0, len(ws.folders))
	for f := range ws.folders {
		names = append(names, f)
	}
	sort.Strings(names)
	for _, f := range names {
		if ws.folders[f] == "watching" {
			watching++
		} else if problem == "" {
			problem = f + ": " + ws.folders[f]
		}
	}
	var out string
	switch {
	case watching == 0:
		out = "Not instant: " + problem
	case watching == 1 && len(ws.folders) == 1:
		out = "Instant: watching the inbox."
	default:
		out = fmt.Sprintf("Instant: watching %d of %d folders.", watching, len(ws.folders))
		if problem != "" {
			out += " " + problem + "."
		}
	}
	return strings.TrimSpace(out + " " + ws.note)
}

// reconcileIdle starts and stops watchers so they match the accounts that
// should be watched.
func (w *Worker) reconcileIdle(ctx context.Context) {
	var list []store.MailAccount
	if err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		list, err = tx.IdleMailAccounts()
		return err
	}); err != nil {
		if ctx.Err() == nil {
			w.log.Warn("cannot list accounts to watch", "err", err)
		}
		return
	}
	want := map[string]store.MailAccount{}
	for _, a := range list {
		want[a.ID] = a
	}
	w.idleMu.Lock()
	defer w.idleMu.Unlock()
	for id, ws := range w.watchers {
		if a, ok := want[id]; !ok || watchKey(a) != ws.key {
			ws.cancel()
			delete(w.watchers, id)
		}
	}
	if ctx.Err() != nil {
		return
	}
	for id, a := range want {
		if _, ok := w.watchers[id]; ok {
			continue
		}
		wctx, cancel := context.WithCancel(ctx)
		ws := &watcher{cancel: cancel, key: watchKey(a), folders: map[string]string{}}
		w.watchers[id] = ws
		go w.watchAccount(wctx, a, ws)
	}
}

// watchKey changes when an account's connection or watched folders change.
func watchKey(a store.MailAccount) string {
	return strings.Join([]string{a.InHost, fmt.Sprint(a.InPort), a.InSecurity, a.InUsername, a.InPassword,
		a.AuthMethod, a.IdleMode}, "\x00")
}

// watchAccount keeps one connection per watched folder open until ctx ends.
func (w *Worker) watchAccount(ctx context.Context, a store.MailAccount, ws *watcher) {
	running := map[string]context.CancelFunc{}
	defer func() {
		for _, cancel := range running {
			cancel()
		}
	}()
	for ctx.Err() == nil {
		names, note := []string{"INBOX"}, ""
		if a.IdleMode == "all" {
			var err error
			if names, note, err = w.idleFolders(ctx, a); err != nil {
				if ctx.Err() != nil {
					return
				}
				w.log.Warn("cannot list the folders to watch", "account", a.ID, "err", err)
				note = "Cannot list the folders: " + err.Error()
				names = []string{"INBOX"} // the inbox is always watched
				for f := range running {
					names = append(names, f) // and what already is
				}
			}
		}
		ws.mu.Lock()
		ws.note = note
		ws.mu.Unlock()
		keep := map[string]bool{}
		for _, n := range names {
			keep[n] = true
			if _, ok := running[n]; ok {
				continue
			}
			fctx, cancel := context.WithCancel(ctx)
			running[n] = cancel
			go w.watchFolder(fctx, a, n, ws)
		}
		for n, cancel := range running {
			if !keep[n] {
				cancel()
				delete(running, n)
				ws.drop(n)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(folderRefresh):
		}
	}
}

// idleFolders lists the folders to watch in every-folder mode: the inbox,
// then junk, then the others by name. Folders that cannot hold mail, copies
// of everything (All Mail) and folders of the user's own writing or
// virtual ones (drafts, starred) are left out, as are folders past the limit.
func (w *Worker) idleFolders(ctx context.Context, a store.MailAccount) ([]string, string, error) {
	c, err := w.dialWatch(ctx, &a)
	if err != nil {
		return nil, "", err
	}
	defer c.Close()
	list, err := c.List()
	if err != nil {
		return nil, "", err
	}
	type folder struct {
		name string
		rank int
	}
	var fs []folder
	for _, mb := range list {
		skip := skipMailbox(mb.Attributes) || isAllMail(mb.Attributes)
		rank := 3
		for _, at := range mb.Attributes {
			switch strings.ToLower(at) {
			case `\drafts`, `\flagged`, `\important`:
				skip = true
			case `\junk`:
				rank = 1
			}
		}
		if strings.EqualFold(mb.Name, "INBOX") {
			rank, skip = 0, false
		}
		if !skip {
			fs = append(fs, folder{mb.Name, rank})
		}
	}
	sort.SliceStable(fs, func(i, j int) bool {
		if fs[i].rank != fs[j].rank {
			return fs[i].rank < fs[j].rank
		}
		return strings.ToLower(fs[i].name) < strings.ToLower(fs[j].name)
	})
	note := ""
	if len(fs) > maxIdleFolders {
		note = fmt.Sprintf("Only the first %d of %d folders are watched; the rest arrive on the schedule.", maxIdleFolders, len(fs))
		fs = fs[:maxIdleFolders]
	}
	if len(fs) == 0 {
		return []string{"INBOX"}, note, nil
	}
	names := make([]string, len(fs))
	for i, f := range fs {
		names[i] = f.name
	}
	return names, note, nil
}

// dialWatch opens a signed-in connection that may sit idle for a long time.
func (w *Worker) dialWatch(ctx context.Context, a *store.MailAccount) (*mailclient.IMAP, error) {
	dialer, maxBytes, err := w.Policy(ctx)
	if err != nil {
		return nil, err
	}
	dialer.IdleTimeout = idleReadTimeout
	ep, _, err := w.Endpoints(ctx, a)
	if err != nil {
		return nil, err
	}
	c, err := mailclient.DialIMAP(ctx, dialer, ep, maxBytes)
	if err != nil {
		return nil, fmt.Errorf("IMAP: %w", err)
	}
	if err := c.Authenticate(ep); err != nil {
		c.Close()
		return nil, fmt.Errorf("IMAP sign-in: %w", err)
	}
	return c, nil
}

// watchFolder keeps a connection open in one folder, reconnecting with a
// growing pause when it fails.
func (w *Worker) watchFolder(ctx context.Context, a store.MailAccount, folder string, ws *watcher) {
	backoff := 5 * time.Second
	first := true
	for ctx.Err() == nil {
		started := time.Now()
		err := w.idleOnce(ctx, a, folder, ws, !first)
		first = false
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errNoIdle) {
			ws.set(folder, err.Error())
			return
		}
		ws.set(folder, "reconnecting: "+err.Error())
		w.log.Info("instant delivery connection lost", "account", a.ID, "folder", folder, "err", err, "retry_in", backoff.String())
		w.Activity.Fail(a.TenantID, "Instant delivery, "+a.Email, err.Error())
		if time.Since(started) > time.Minute {
			backoff = 5 * time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// idleOnce connects and listens until the connection fails or ctx ends.
// After a reconnect it syncs once, for mail that arrived in between.
func (w *Worker) idleOnce(ctx context.Context, a store.MailAccount, folder string, ws *watcher, catchUp bool) error {
	c, err := w.dialWatch(ctx, &a)
	if err != nil {
		return err
	}
	defer c.Close()
	if !c.HasCap("IDLE") {
		return errNoIdle
	}
	if _, err := c.Examine(folder); err != nil {
		return err
	}
	ws.set(folder, "watching")
	if catchUp {
		w.requestSync(a.ID)
	}
	for ctx.Err() == nil {
		changed, err := c.Idle(ctx, idleRenew)
		if err != nil {
			return err
		}
		if changed {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(idleSettle):
			}
			w.fastFolder(ctx, a, c, folder)
			w.requestSync(a.ID)
		}
	}
	return nil
}

// fastFolder stores the new mail of the folder that changed over the
// watcher's own connection, so it is announced within a second or two. It
// does nothing else: the full sync that follows copies flags, other folders
// and queued changes. It skips when a sync of the account is running, which
// then finds the mail itself.
func (w *Worker) fastFolder(ctx context.Context, a store.MailAccount, c *mailclient.IMAP, folder string) {
	if _, busy := w.running.LoadOrStore(a.ID, struct{}{}); busy {
		return
	}
	defer w.running.Delete(a.ID)
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, maxBytes, err := w.Policy(ctx)
	var mb *store.Mailbox
	if err == nil {
		err = w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
			mb, err = tx.MailboxByRemote(a.ID, folder)
			return err
		})
	}
	if err != nil || mb == nil {
		return
	}
	st := stats{started: time.Now()}
	if _, _, err := w.syncNewMail(ctx, a, c, mb, maxBytes, &st); err != nil {
		w.log.Info("quick sync of a folder failed, the full sync follows", "account", a.ID, "folder", folder, "err", err)
		return
	}
	if st.stored > 0 && w.OnNewMail != nil {
		w.OnNewMail()
	}
	if st.stored > 0 && w.OnChanged != nil {
		w.OnChanged(a)
	}
}

// requestSync syncs an account now. A sync that is running may have missed
// what just arrived, so another follows it.
func (w *Worker) requestSync(accountID string) {
	if _, busy := w.running.Load(accountID); busy {
		w.again.Store(accountID, struct{}{})
	}
	w.markSync(accountID)
	w.Kick()
}

// requestAgain asks for the sync that follows one that missed a change. The
// running mark is still set for a moment, so the worker is kicked later.
func (w *Worker) requestAgain(accountID string) {
	w.markSync(accountID)
	time.AfterFunc(500*time.Millisecond, w.Kick)
}

func (w *Worker) markSync(accountID string) {
	if err := w.store.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error {
		return tx.RequestSync(accountID)
	}); err != nil {
		w.log.Warn("cannot request a sync", "account", accountID, "err", err)
	}
}
