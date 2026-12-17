package mailtools

import (
	"context"
	"encoding/json"
	"errors"
	"net/mail"
	"strings"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/actions"
	"github.com/abnormisdictum/maildaemon/internal/mailclient"
	"github.com/abnormisdictum/maildaemon/internal/mailparse"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// The tools that change mail. Outside AI clients get them only when the
// user allows it (Env.AllowWrite). They are built on package actions, the
// same changes as in the web app, and never send or delete anything: a
// reply is only saved as a draft for the user to look at and send.

const (
	maxChange     = 50    // messages one call may change
	maxDraftChars = 20000 // the text of a draft
	maxRecipients = 20
	quoteChars    = 4000 // how much of the original a reply quotes
)

var idsSchema = map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "minItems": 1, "maxItems": maxChange,
	"description": "The messages' ids, from find_in_messages or search_messages (at most 50)."}

func changeSchema(extra map[string]any, required ...string) map[string]any {
	props := map[string]any{"ids": idsSchema}
	for k, v := range extra {
		props[k] = v
	}
	return map[string]any{"type": "object", "properties": props, "required": append([]string{"ids"}, required...), "additionalProperties": false}
}

var writeTools = []Tool{
	{
		Name:  "mark_read",
		Title: "Mark messages read or unread",
		Description: "Mark messages as read (the default) or unread. The change is made in MailDaemon and on the mail server. " +
			"Returns how many changed and why any could not.",
		Input: changeSchema(map[string]any{"read": prop("boolean", "true to mark as read (default), false for unread.")}),
		Write: true,
		run:   runMarkRead,
	},
	{
		Name:        "tag_messages",
		Title:       "Add or remove tags",
		Description: "Add tags to messages and/or remove tags from them. Tags are short lowercase labels (see list_folders for the tags in use).",
		Input: changeSchema(map[string]any{
			"add":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Tags to add."},
			"remove": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Tags to remove."},
		}),
		Write: true,
		run:   runTag,
	},
	{
		Name:  "move_messages",
		Title: "Move messages to a folder",
		Description: "Move messages to another folder of the same account, here and on the mail server. Messages are never deleted. " +
			"Returns how many moved and why any could not.",
		Input: changeSchema(map[string]any{
			"folder":  prop("string", "The folder's name (such as 'Archive') or id, from list_folders."),
			"account": prop("string", "The account's email address or id, when several accounts have a folder with that name."),
		}, "folder"),
		Write: true,
		run:   runMove,
	},
	{
		Name:  "draft_reply",
		Title: "Save a draft reply",
		Description: "Write a reply to a message and save it as a draft, with the usual 'Re:' subject, the recipients and the original quoted. " +
			"Nothing is sent: the user looks at the draft and sends it themselves. You write only the text of the reply.",
		Input: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":        prop("string", "The id of the message to reply to."),
				"body":      prop("string", "The text of the reply, without the quoted original."),
				"reply_all": prop("boolean", "Also reply to the other recipients (default: only to the sender)."),
			},
			"required":             []string{"id", "body"},
			"additionalProperties": false,
		},
		Write: true,
		run:   runDraftReply,
	},
	{
		Name:  "draft_message",
		Title: "Save a draft message",
		Description: "Write a new message and save it as a draft in one of the user's accounts. Nothing is sent: the user looks at the draft " +
			"and sends it themselves. Use draft_reply to answer a message.",
		Input: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"account": prop("string", "The account to write from: its email address or id, from list_folders."),
				"to":      prop("string", "Recipients, separated by commas."),
				"cc":      prop("string", "Cc recipients, separated by commas."),
				"subject": prop("string", "The subject."),
				"body":    prop("string", "The text of the message."),
			},
			"required":             []string{"account", "to", "subject", "body"},
			"additionalProperties": false,
		},
		Write: true,
		run:   runDraftMessage,
	},
}

// ---- changing messages ----

type markArgs struct {
	IDs  []string `json:"ids"`
	Read *bool    `json:"read,omitempty"`
}

type tagArgs struct {
	IDs    []string `json:"ids"`
	Add    []string `json:"add,omitempty"`
	Remove []string `json:"remove,omitempty"`
}

type moveArgs struct {
	IDs     []string `json:"ids"`
	Folder  string   `json:"folder"`
	Account string   `json:"account,omitempty"`
}

func runMarkRead(ctx context.Context, e *Env, raw json.RawMessage) (any, error) {
	var a markArgs
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	kind := "seen"
	if a.Read != nil && !*a.Read {
		kind = "unseen"
	}
	return e.change(ctx, a.IDs, actions.Action{Type: kind})
}

func runTag(ctx context.Context, e *Env, raw json.RawMessage) (any, error) {
	var a tagArgs
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	var steps []actions.Action
	if len(a.Add) > 0 {
		steps = append(steps, actions.Action{Type: "tag", Tags: a.Add})
	}
	if len(a.Remove) > 0 {
		steps = append(steps, actions.Action{Type: "untag", Tags: a.Remove})
	}
	if len(steps) == 0 {
		return nil, argErr("Give tags to add or to remove.")
	}
	return e.change(ctx, a.IDs, steps...)
}

func runMove(ctx context.Context, e *Env, raw json.RawMessage) (any, error) {
	var a moveArgs
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	accountID := ""
	if strings.TrimSpace(a.Account) != "" {
		var err error
		if accountID, err = e.accountByName(strings.TrimSpace(a.Account)); err != nil {
			return nil, err
		}
	}
	box, err := e.folderByName(strings.TrimSpace(a.Folder), accountID)
	if err != nil {
		return nil, err
	}
	return e.change(ctx, a.IDs, actions.Action{Type: "move", MailboxID: box.ID})
}

type failure struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// change applies steps to each message, one transaction per message, and
// reports how many were changed and why the others were not.
func (e *Env) change(ctx context.Context, ids []string, steps ...actions.Action) (any, error) {
	ids, err := cleanIDs(ids)
	if err != nil {
		return nil, err
	}
	for i := range steps {
		if err := steps[i].Validate(); err != nil {
			return nil, argErr("%s", err.Error())
		}
	}
	who := actions.Actor{TenantID: e.TenantID, UserID: e.UserID}
	changed, queued, failed := 0, false, []failure{}
	for _, id := range ids {
		q, err := e.changeOne(ctx, who, id, steps)
		if reason, ok := reasonOf(err); ok {
			failed = append(failed, failure{id, reason})
			continue
		} else if err != nil {
			return nil, err
		}
		changed, queued = changed+1, queued || q
	}
	if queued && e.Kick != nil {
		e.Kick()
	}
	return map[string]any{"changed": changed, "failed": failed}, nil
}

// changeOne applies steps to one message the assistant may use, and says
// whether a change was queued for the mail server.
func (e *Env) changeOne(ctx context.Context, who actions.Actor, id string, steps []actions.Action) (queued bool, err error) {
	err = e.tx(ctx, func(tx *store.Tx) error {
		ref, err := tx.MessageRef(id)
		if err != nil {
			return err
		}
		if !e.Scope.Allows(ref.AccountID, ref.MailboxID) {
			return argErr("This message is outside the mail the assistant may use.")
		}
		for _, a := range steps {
			q, err := actions.Apply(tx, who, id, a)
			if err != nil {
				return err
			}
			queued = queued || q
		}
		return nil
	})
	return queued, err
}

// cleanIDs trims and de-duplicates ids and checks how many there are.
func cleanIDs(ids []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if len(out) == 0 || len(out) > maxChange {
		return nil, argErr("Give 1 to %d message ids.", maxChange)
	}
	return out, nil
}

// reasonOf says in words why one message could not be changed, when the
// reason is for the model; other errors are failures of MailDaemon.
func reasonOf(err error) (string, bool) {
	var ae *ArgError
	var ce *actions.Error
	switch {
	case err == nil:
		return "", false
	case errors.As(err, &ae):
		return ae.Msg, true
	case errors.As(err, &ce):
		return ce.Msg, true
	case isMissing(err):
		return "There is no such message.", true
	}
	return "", false
}

// ---- drafts ----

type replyArgs struct {
	ID       string `json:"id"`
	Body     string `json:"body"`
	ReplyAll bool   `json:"reply_all,omitempty"`
}

type draftArgs struct {
	Account string `json:"account"`
	To      string `json:"to"`
	Cc      string `json:"cc,omitempty"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

func runDraftReply(ctx context.Context, e *Env, raw json.RawMessage) (any, error) {
	var a replyArgs
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if err := checkBody(a.Body); err != nil {
		return nil, err
	}
	d, err := e.message(ctx, a.ID)
	if err != nil {
		return nil, err
	}
	acct, ok := e.accounts[d.AccountID]
	if !ok {
		return nil, argErr("The message's account is not available.")
	}
	draft := ReplyDraft(d, acct.Email, a.Body, a.ReplyAll, e.loc())
	return e.saveDraft(ctx, acct, draft)
}

func runDraftMessage(ctx context.Context, e *Env, raw json.RawMessage) (any, error) {
	var a draftArgs
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if err := checkBody(a.Body); err != nil {
		return nil, err
	}
	id, err := e.accountByName(strings.TrimSpace(a.Account))
	if err != nil {
		return nil, err
	}
	if !e.accountAllowed(id) {
		return nil, argErr("This account is outside the mail the assistant may use.")
	}
	draft := mailclient.Draft{Subject: a.Subject, Body: a.Body}
	if draft.To, err = parseAddresses("to", a.To); err != nil {
		return nil, err
	}
	if draft.Cc, err = parseAddresses("cc", a.Cc); err != nil {
		return nil, err
	}
	if len(draft.To) == 0 {
		return nil, argErr("Add at least one recipient in to.")
	}
	return e.saveDraft(ctx, e.accounts[id], draft)
}

func checkBody(body string) error {
	if strings.TrimSpace(body) == "" || len([]rune(body)) > maxDraftChars {
		return argErr("body must have text, at most %d characters.", maxDraftChars)
	}
	return nil
}

func parseAddresses(field, s string) ([]mail.Address, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	list, err := mail.ParseAddressList(s)
	if err != nil {
		return nil, argErr("Check the addresses in %s: %v. Separate several with commas.", field, err)
	}
	if len(list) > maxRecipients {
		return nil, argErr("At most %d recipients.", maxRecipients)
	}
	out := make([]mail.Address, len(list))
	for i, a := range list {
		out[i] = *a
	}
	return out, nil
}

// accountAllowed reports whether the assistant may use any folder of the account.
func (e *Env) accountAllowed(accountID string) bool {
	for _, b := range e.boxes {
		if b.AccountID == accountID {
			return true
		}
	}
	return false
}

// ReplyDraft is a reply to d from the account with address own: to the
// sender (or the Reply-To), with everyone else too for replyAll, the "Re:"
// subject, the threading headers, and the original quoted below body.
func ReplyDraft(d *store.MessageDetail, own, body string, replyAll bool, loc *time.Location) mailclient.Draft {
	sent := map[string]bool{strings.ToLower(own): true}
	add := func(list *[]mail.Address, name, addr string) {
		if key := strings.ToLower(addr); addr != "" && !sent[key] {
			sent[key] = true
			*list = append(*list, mail.Address{Name: name, Address: addr})
		}
	}
	var to, cc []mail.Address
	replyTo := false
	for _, x := range d.Addresses {
		if x.Field == "reply-to" {
			add(&to, x.Name, x.Address)
			replyTo = true
		}
	}
	if !replyTo {
		add(&to, d.FromName, d.FromAddress)
	}
	if replyAll {
		for _, x := range d.Addresses {
			switch x.Field {
			case "to":
				add(&to, x.Name, x.Address)
			case "cc":
				add(&cc, x.Name, x.Address)
			}
		}
	}
	subject := strings.TrimSpace(d.Subject)
	if !strings.HasPrefix(strings.ToLower(subject), "re:") {
		subject = "Re: " + subject
	}
	draft := mailclient.Draft{To: to, Cc: cc, Subject: subject, Body: body + "\n\n" + quote(d, loc)}
	if d.MessageID != "" {
		draft.InReplyTo = d.MessageID
		draft.References = strings.TrimSpace(d.References + " " + d.MessageID)
	}
	return draft
}

// quote is the original message as quoted in a reply.
func quote(d *store.MessageDetail, loc *time.Location) string {
	text, _ := cut(d.TextBody, quoteChars)
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight("> "+l, " ")
	}
	when := d.SortDate.In(loc).Format("2006-01-02 15:04")
	return "On " + when + ", " + sender(d.FromName, d.FromAddress) + " wrote:\n" + strings.Join(lines, "\n")
}

// saveDraft stores a draft in the account's Drafts folder on the server, or
// in a Drafts folder of MailDaemon's own when the server has none, and
// reports where it is.
func (e *Env) saveDraft(ctx context.Context, acct store.MailAccount, d mailclient.Draft) (any, error) {
	d.From = mail.Address{Name: acct.SenderName, Address: acct.Email}
	raw, _, err := mailclient.Build(d, time.Now())
	if err != nil {
		return nil, argErr("The draft could not be made: %v.", err)
	}
	var id, where string
	err = e.tx(ctx, func(tx *store.Tx) error {
		box, upload, err := draftsFolder(tx, e, acct)
		if err != nil {
			return err
		}
		where = box.Name
		now := time.Now().UTC()
		if id, err = tx.StoreMessage(store.NewMessage{TenantID: e.TenantID, UserID: e.UserID, AccountID: acct.ID,
			MailboxID: box.ID, InternalDate: &now, Seen: true}, mailparse.Parse(raw)); err != nil || !upload {
			return err
		}
		return tx.QueueOp(store.MailOp{TenantID: e.TenantID, UserID: e.UserID, AccountID: acct.ID,
			Kind: "append", MessageID: id, Mailbox: box.RemoteName, Raw: raw})
	})
	if err != nil {
		return nil, err
	}
	if e.Kick != nil {
		e.Kick()
	}
	return map[string]any{"draft_id": id, "saved_in": where, "account": acct.Email, "subject": d.Subject,
		"note": "Saved as a draft. It has not been sent: the user looks at it and sends it."}, nil
}

// draftsFolder picks where a draft goes, and whether it is uploaded to the
// server (so the user sees it in their other mail apps too).
func draftsFolder(tx *store.Tx, e *Env, acct store.MailAccount) (box *store.Mailbox, upload bool, err error) {
	if acct.InProtocol == "imap" {
		if box, err := tx.ServerMailboxByRole(acct.ID, "drafts"); err == nil {
			return box, true, nil
		}
	}
	box = &store.Mailbox{AccountID: acct.ID, RemoteName: "maildaemon:drafts", Name: "Drafts from MailDaemon",
		Role: "drafts", Local: true, Attributes: []string{}}
	return box, false, tx.UpsertMailbox(e.TenantID, e.UserID, box)
}
