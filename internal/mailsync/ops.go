package mailsync

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/mailclient"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Changes made in MailDaemon (read state, delete, move, upload of sent mail)
// are queued in mail_ops and applied here at the start of each sync, in the
// order they were made. A failed change is retried 5 times every 3 seconds,
// then with backoff; the account shows the error until it succeeds or the
// user discards it.

var errPositionUnknown = errors.New("the message's position on the server is not known yet; it will be retried after the next sync")

func (w *Worker) dueOps(ctx context.Context, accountID string) ([]store.MailOp, error) {
	var ops []store.MailOp
	err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		ops, err = tx.DueOps(accountID)
		return err
	})
	return ops, err
}

func (w *Worker) finishOp(op store.MailOp, err error) {
	_ = w.store.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error {
		if err == nil {
			return tx.OpDone(op.ID)
		}
		return tx.OpFailed(op.ID, err.Error())
	})
}

func (w *Worker) setUID(ctx context.Context, messageID string, uid int64) {
	if messageID == "" || uid <= 0 {
		return
	}
	_ = w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error { return tx.SetMessageUID(messageID, uid) })
}

func (w *Worker) applyIMAPOps(ctx context.Context, a store.MailAccount, c *mailclient.IMAP) error {
	ops, err := w.dueOps(ctx, a.ID)
	if err != nil || len(ops) == 0 {
		return err
	}
	selected := ""
	selectBox := func(name string) error {
		if name == selected {
			return nil
		}
		if _, err := c.Select(name); err != nil {
			return err
		}
		selected = name
		return nil
	}
	for _, op := range ops {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := w.applyIMAPOp(ctx, c, op, selectBox)
		w.finishOp(op, err)
		if err != nil && isConnErr(err) {
			return err
		}
	}
	return nil
}

func (w *Worker) applyIMAPOp(ctx context.Context, c *mailclient.IMAP, op store.MailOp, selectBox func(string) error) error {
	switch op.Kind {
	case "seen", "unseen", "flag", "unflag":
		// Act on where the message is now; it may have moved since.
		var ref *store.MessageRef
		err := w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
			ref, err = tx.MessageRef(op.MessageID)
			return err
		})
		if errors.Is(err, store.ErrNotFound) {
			return nil // deleted meanwhile
		}
		if err != nil {
			return err
		}
		if ref.Local {
			return nil
		}
		if ref.RemoteUID == nil {
			return errPositionUnknown
		}
		if err := selectBox(ref.RemoteName); err != nil {
			return err
		}
		if op.Kind == "flag" || op.Kind == "unflag" {
			return c.StoreFlag(*ref.RemoteUID, op.Kind == "flag", `\Flagged`)
		}
		return c.StoreFlag(*ref.RemoteUID, op.Kind == "seen", `\Seen`)

	case "delete":
		if op.RemoteUID == nil {
			return errPositionUnknown
		}
		if err := selectBox(op.Mailbox); err != nil {
			return err
		}
		if err := c.StoreFlag(*op.RemoteUID, true, `\Deleted`); err != nil {
			return err
		}
		err := c.Expunge(*op.RemoteUID)
		if errors.Is(err, mailclient.ErrUnsupported) {
			// Without UIDPLUS a single message can't be expunged safely. It stays
			// marked deleted and disappears when the server or another client expunges.
			w.log.Info("message marked deleted; server lacks UIDPLUS so it was not expunged", "account", op.AccountID)
			return nil
		}
		return err

	case "move":
		if op.RemoteUID == nil {
			return errPositionUnknown
		}
		if err := selectBox(op.Mailbox); err != nil {
			return err
		}
		newUID, err := c.Move(*op.RemoteUID, op.Target)
		if err != nil {
			return err
		}
		w.setUID(ctx, op.MessageID, newUID)
		return nil

	case "append":
		newUID, err := c.Append(op.Mailbox, `\Seen`, op.Raw)
		if err != nil {
			return err
		}
		w.setUID(ctx, op.MessageID, newUID)
		return nil
	}
	return fmt.Errorf("unknown change %q", op.Kind)
}

// applyPOP3Ops deletes messages on a POP3 server. Deletions take effect when
// the session ends with QUIT.
func (w *Worker) applyPOP3Ops(ctx context.Context, a store.MailAccount, c *mailclient.POP3, list []mailclient.PopMessage) error {
	ops, err := w.dueOps(ctx, a.ID)
	if err != nil || len(ops) == 0 {
		return err
	}
	numbers := map[string]int{}
	for _, m := range list {
		numbers[m.UIDL] = m.Number
	}
	for _, op := range ops {
		if op.Kind != "delete" || op.POP3UIDL == nil {
			w.finishOp(op, nil) // POP3 has no flags or folders; nothing to do on the server
			continue
		}
		n, ok := numbers[*op.POP3UIDL]
		if !ok {
			w.finishOp(op, nil) // already gone from the server
			continue
		}
		err := c.Dele(n)
		w.finishOp(op, err)
		if err != nil && isConnErr(err) {
			return err
		}
	}
	return nil
}

// refreshFlags copies read state and stars (\Flagged) from the server for
// messages already downloaded. With CONDSTORE it runs only when something
// changed.
// Without CONDSTORE the server cannot say what changed, so every refresh
// reads the flags of every message. In a big folder that is done at most this
// often, so that the sync after each new message stays short; read state
// changed elsewhere shows up within this time.
const (
	bigFolder      = 2000
	bigFolderFlags = 5 * time.Minute
)

// flagsFresh reports whether a big folder's flags were refreshed recently.
func (w *Worker) flagsFresh(mailboxID string, exists int64) bool {
	if exists <= bigFolder {
		return false
	}
	at, ok := w.flagsAt.Load(mailboxID)
	return ok && time.Since(at.(time.Time)) < bigFolderFlags
}

func (w *Worker) refreshFlags(ctx context.Context, c *mailclient.IMAP, mb *store.Mailbox, status *mailclient.MailboxStatus, st *stats) error {
	if status.HighestModSeq != 0 && status.HighestModSeq == mb.ModSeq {
		return nil
	}
	if status.HighestModSeq == 0 && w.flagsFresh(mb.ID, status.Exists) {
		return nil
	}
	flags, err := c.FetchFlags()
	if err != nil {
		return err
	}
	w.flagsAt.Store(mb.ID, time.Now())
	uids := make([]int64, 0, len(flags))
	seen := make([]bool, 0, len(flags))
	flagged := make([]bool, 0, len(flags))
	for uid, f := range flags {
		uids = append(uids, uid)
		seen = append(seen, hasFlag(f, `\Seen`))
		flagged = append(flagged, hasFlag(f, `\Flagged`))
	}
	st.flags = true
	return w.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		if err := tx.ApplyServerFlags(mb.ID, uids, seen, flagged); err != nil {
			return err
		}
		mb.ModSeq = status.HighestModSeq
		return tx.SetMailboxModSeq(mb.ID, status.HighestModSeq)
	})
}
