package actions

import (
	"errors"

	"github.com/abnormisdictum/maildaemon/internal/spam"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// MarkSpam marks a message as spam and does with it what the user's settings
// say. by is who decided: "user", "rule" or "filter".
func MarkSpam(tx *store.Tx, who Actor, id, by string) (queued bool, err error) {
	set, _, err := tx.SpamSettings(who.UserID, who.TenantID)
	if err != nil {
		return false, err
	}
	if err := judge(tx, who, id, true, by); err != nil {
		return false, err
	}
	if set.MarkRead {
		if queued, err = setFlag(tx, who, id, "seen", func() error { return tx.SetSeen(id, true) }); err != nil {
			return false, err
		}
	}
	moved := false
	switch set.Action {
	case store.SpamToJunk:
		moved, err = toJunk(tx, who, id)
	case store.SpamDelete:
		moved, err = deleteSpam(tx, who, id)
	}
	return queued || moved, err
}

// markNotSpam clears the mark and brings a message back from the Junk folder.
func markNotSpam(tx *store.Tx, who Actor, id string) (queued bool, err error) {
	if err := judge(tx, who, id, false, who.by()); err != nil {
		return false, err
	}
	ref, err := tx.MessageRef(id)
	if err != nil {
		return false, err
	}
	if junk, err := tx.IsJunkMailbox(ref.MailboxID); err != nil || !junk {
		return false, err
	}
	inbox, err := tx.ServerMailboxByRole(ref.AccountID, "inbox")
	if err != nil {
		return false, err
	}
	if ref.Protocol == "pop3" {
		return false, tx.MoveMessage(id, inbox.ID)
	}
	return true, move(tx, who, id, inbox.ID)
}

// judge records the decision and, when the person made it, teaches their filter.
func judge(tx *store.Tx, who Actor, id string, isSpam bool, by string) error {
	if who.ByHand {
		m, err := tx.SpamMessage(id)
		if err != nil {
			return err
		}
		if err := spam.Learn(tx, who.UserID, who.TenantID, m, isSpam); err != nil {
			return err
		}
	}
	return tx.SetSpam(id, isSpam, by)
}

// moveByUser moves a message; moving it into or out of the Junk folder is
// also saying whether it is spam.
func moveByUser(tx *store.Tx, who Actor, id, mailboxID string) error {
	ref, err := tx.MessageRef(id)
	if err != nil {
		return err
	}
	if err := move(tx, who, id, mailboxID); err != nil {
		return err
	}
	from, err := tx.IsJunkMailbox(ref.MailboxID)
	if err != nil {
		return err
	}
	target, err := tx.MailboxByID(mailboxID)
	if err != nil {
		return err
	}
	to, err := tx.IsJunkMailbox(mailboxID)
	if err != nil || from == to || target.Role == "trash" || !who.ByHand {
		return err
	}
	return judge(tx, who, id, to, who.by())
}

// toJunk moves a message to its account's Junk folder. POP3 has no folders,
// so there the Junk folder exists only in MailDaemon. An IMAP account
// without a Junk folder keeps the message where it is, marked as spam.
func toJunk(tx *store.Tx, who Actor, id string) (queued bool, err error) {
	ref, err := tx.MessageRef(id)
	if err != nil {
		return false, err
	}
	pop3 := ref.Protocol == "pop3"
	junk, err := tx.JunkMailbox(ref.AccountID)
	if errors.Is(err, store.ErrNotFound) && pop3 {
		junk = &store.Mailbox{AccountID: ref.AccountID, RemoteName: "Junk", Name: "Junk", Role: "junk", Local: true}
		err = tx.CreateMailbox(who.TenantID, who.UserID, junk)
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	case junk.ID == ref.MailboxID:
		return false, nil
	case pop3:
		return false, tx.MoveMessage(id, junk.ID)
	case ref.Local || junk.Local:
		return false, nil
	}
	return true, move(tx, who, id, junk.ID)
}

func deleteSpam(tx *store.Tx, who Actor, id string) (queued bool, err error) {
	ref, err := tx.MessageRef(id)
	if err != nil {
		return false, err
	}
	return remove(tx, who, id, !ref.Local || ref.POP3UIDL != nil)
}
