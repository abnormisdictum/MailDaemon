// Package actions changes messages: read state, stars, importance, tags,
// moving and deleting. The API, the rules engine and the AI assistant all
// act through it, so a change means the same thing wherever it comes from:
// it is made in MailDaemon at once and, where the server keeps that state,
// queued for the server.
package actions

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Action is one change. The same vocabulary is used by rules and the AI.
type Action struct {
	Type       string   `json:"type"`                  // see Types
	Importance int      `json:"importance,omitempty"`  // importance: -1, 0 or 1
	Tags       []string `json:"tags,omitempty"`        // tag, untag
	MailboxID  string   `json:"mailbox_id,omitempty"`  // move
	FromServer bool     `json:"from_server,omitempty"` // delete: also on the mail server
}

// Types lists the action types and what they do, for the UI and the AI.
var Types = map[string]string{
	"seen":       "mark as read",
	"unseen":     "mark as unread",
	"star":       "star (synced to the server as flagged)",
	"unstar":     "remove the star",
	"importance": "set importance: 1 high, 0 normal, -1 low",
	"tag":        "add tags",
	"untag":      "remove tags",
	"move":       "move to a folder of the same account",
	"delete":     "delete; from_server also deletes it on the mail server",
	"spam":       "mark as spam: it goes where the user's spam settings say",
	"not_spam":   "mark as not spam: back to the inbox if it is in the Junk folder",
}

// Error is a change that cannot be made; its message is for the user.
type Error struct {
	Field string
	Msg   string
}

func (e *Error) Error() string { return e.Msg }

func fail(field, format string, a ...any) error { return &Error{field, fmt.Sprintf(format, a...)} }

// Actor is whose mail is changed. ByHand is set when the person made the
// decision about this very message: only then does it teach their spam
// filter. Rules, the filter itself and AI must not teach it.
type Actor struct {
	TenantID, UserID string
	ByHand           bool
}

// by is the actor's name in the record of who decided about spam.
func (a Actor) by() string {
	if a.ByHand {
		return "user"
	}
	return "rule"
}

const (
	maxTags   = 20
	maxTagLen = 40
)

// NormalizeTags trims, lowercases and de-duplicates tags and checks them.
func NormalizeTags(in []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, t := range in {
		t = strings.ToLower(strings.Join(strings.Fields(t), " "))
		if t == "" || seen[t] {
			continue
		}
		if utf8.RuneCountInString(t) > maxTagLen {
			return nil, fail("tags", "A tag can be at most %d characters.", maxTagLen)
		}
		for _, r := range t {
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" -_./&+", r) {
				return nil, fail("tags", "Tags can contain letters, digits, spaces and - _ . / & +.")
			}
		}
		seen[t] = true
		out = append(out, t)
	}
	if len(out) > maxTags {
		return nil, fail("tags", "At most %d tags at a time.", maxTags)
	}
	return out, nil
}

// Validate checks an action and normalizes its tags.
func (a *Action) Validate() error {
	switch a.Type {
	case "seen", "unseen", "star", "unstar":
	case "importance":
		if a.Importance < -1 || a.Importance > 1 {
			return fail("importance", "Importance is -1 (low), 0 (normal) or 1 (high).")
		}
	case "tag", "untag":
		tags, err := NormalizeTags(a.Tags)
		if err != nil {
			return err
		}
		if len(tags) == 0 {
			return fail("tags", "Name at least one tag.")
		}
		a.Tags = tags
	case "move":
		if a.MailboxID == "" {
			return fail("mailbox_id", "Choose a folder to move to.")
		}
	case "delete", "spam", "not_spam":
	default:
		return fail("type", "Unknown action %q.", a.Type)
	}
	return nil
}

// Describe says in words what an action does.
func (a Action) Describe(folderName func(id string) string) string {
	switch a.Type {
	case "importance":
		return map[int]string{1: "mark as important", 0: "mark as normal importance", -1: "mark as low importance"}[a.Importance]
	case "tag":
		return "tag with " + strings.Join(a.Tags, ", ")
	case "untag":
		return "remove the tags " + strings.Join(a.Tags, ", ")
	case "move":
		return "move to “" + folderName(a.MailboxID) + "”"
	case "delete":
		if a.FromServer {
			return "delete from MailDaemon and the mail server"
		}
		return "delete from MailDaemon only"
	case "spam":
		return "mark as spam"
	case "not_spam":
		return "never treat as spam"
	}
	return Types[a.Type]
}

// Apply makes one change to one message in the caller's transaction and
// reports whether a server change was queued (the caller then wakes the
// sync worker). The action must be valid.
func Apply(tx *store.Tx, who Actor, id string, a Action) (queued bool, err error) {
	switch a.Type {
	case "seen", "unseen":
		return setFlag(tx, who, id, a.Type, func() error { return tx.SetSeen(id, a.Type == "seen") })
	case "star", "unstar":
		kind := map[string]string{"star": "flag", "unstar": "unflag"}[a.Type]
		return setFlag(tx, who, id, kind, func() error { return tx.SetStarred(id, a.Type == "star") })
	case "importance":
		return false, tx.SetImportance(id, a.Importance)
	case "tag":
		return false, tx.AddTags(id, a.Tags)
	case "untag":
		return false, tx.RemoveTags(id, a.Tags)
	case "move":
		return true, moveByUser(tx, who, id, a.MailboxID)
	case "delete":
		return remove(tx, who, id, a.FromServer)
	case "spam":
		return MarkSpam(tx, who, id, who.by())
	case "not_spam":
		return markNotSpam(tx, who, id)
	}
	return false, fail("type", "Unknown action %q.", a.Type)
}

// setFlag changes a flag here and queues it for IMAP folders on a server.
func setFlag(tx *store.Tx, who Actor, id, kind string, local func() error) (bool, error) {
	ref, err := tx.MessageRef(id)
	if err != nil {
		return false, err
	}
	if err := local(); err != nil {
		return false, err
	}
	if ref.Local || ref.Protocol != "imap" {
		return false, nil // POP3 and MailDaemon-only folders keep no flags on a server
	}
	return true, tx.QueueOp(store.MailOp{TenantID: who.TenantID, UserID: who.UserID, AccountID: ref.AccountID,
		Kind: kind, MessageID: ref.ID, Mailbox: ref.RemoteName})
}

// move moves a message to another folder of the same IMAP account.
func move(tx *store.Tx, who Actor, id, mailboxID string) error {
	ref, err := tx.MessageRef(id)
	if err != nil {
		return err
	}
	target, err := tx.MailboxByID(mailboxID)
	if errors.Is(err, store.ErrNotFound) {
		return fail("mailbox_id", "The target folder no longer exists.")
	} else if err != nil {
		return err
	}
	switch {
	case ref.Protocol != "imap":
		return fail("mailbox_id", "POP3 accounts have no folders on the server.")
	case target.AccountID != ref.AccountID:
		return fail("mailbox_id", "Messages can only be moved within the same account.")
	case ref.Local || target.Local:
		return fail("mailbox_id", "Messages in folders that exist only in MailDaemon cannot be moved.")
	case target.ID == ref.MailboxID:
		return fail("mailbox_id", "The message is already in that folder.")
	case ref.RemoteUID == nil:
		return fail("mailbox_id", "The message's position on the server is not known yet. Try again after the next sync.")
	}
	if err := tx.MoveMessage(ref.ID, target.ID); err != nil {
		return err
	}
	return tx.QueueOp(store.MailOp{TenantID: who.TenantID, UserID: who.UserID, AccountID: ref.AccountID,
		Kind: "move", MessageID: ref.ID, Mailbox: ref.RemoteName, RemoteUID: ref.RemoteUID, Target: target.RemoteName})
}

// remove deletes a message from MailDaemon and, with fromServer, from its
// server. A tombstone keeps a message that stays on the server from being
// downloaded again.
func remove(tx *store.Tx, who Actor, id string, fromServer bool) (bool, error) {
	ref, err := tx.MessageRef(id)
	if err != nil {
		return false, err
	}
	if fromServer && ref.Local && ref.POP3UIDL == nil {
		return false, fail("from", "This message exists only in MailDaemon.")
	}
	if err := tx.DeleteMessage(ref, who.TenantID, who.UserID); err != nil {
		return false, err
	}
	if !fromServer {
		return false, nil
	}
	return true, tx.QueueOp(store.MailOp{TenantID: who.TenantID, UserID: who.UserID, AccountID: ref.AccountID,
		Kind: "delete", Mailbox: ref.RemoteName, RemoteUID: ref.RemoteUID, POP3UIDL: ref.POP3UIDL})
}
