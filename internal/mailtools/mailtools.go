// Package mailtools gives an AI model tools over one user's mail. Tools()
// are the four read-only ones the Ask AI assistant offers to LocalAI through
// function calling: search, count, read, and list folders. The MCP endpoint
// offers outside AI clients these and more (see Available): finding words
// in messages, attachments, and, when the user allows it, changes. Every
// call runs in the user's database scope (row-level security) and only sees
// the mail the user lets the AI use.
package mailtools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Limits on what one call returns, so a model's context is not flooded.
const (
	maxList      = 50
	defaultList  = 20
	maxOffset    = 2000
	maxGroups    = 25
	maxRead      = 12000
	defaultRead  = 4000
	snippetChars = 160
)

// Env is who the tools work for.
type Env struct {
	Store    *store.Store
	TenantID string
	UserID   string
	Scope    *store.MailScope // the mail the AI may use; nil for all
	Loc      *time.Location   // for dates in and out; nil for UTC
	Refs     *Refs            // numbers messages for citations; may be nil

	AllowWrite bool   // the user lets this client change mail (the write tools)
	Kick       func() // wakes the sync worker after a change the server must follow; may be nil

	once     sync.Once
	boxes    map[string]store.Mailbox
	accounts map[string]store.MailAccount
	loadErr  error
}

func (e *Env) loc() *time.Location {
	if e.Loc == nil {
		return time.UTC
	}
	return e.Loc
}

func (e *Env) tx(ctx context.Context, fn func(*store.Tx) error) error {
	return e.Store.Tx(ctx, store.UserScope(e.TenantID, e.UserID), fn)
}

// load reads the user's accounts and folders once, for names.
func (e *Env) load(ctx context.Context) error {
	e.once.Do(func() {
		e.loadErr = e.tx(ctx, func(tx *store.Tx) error {
			accs, err := tx.ListMailAccounts(e.UserID)
			if err != nil {
				return err
			}
			boxes, err := tx.ListMailboxes(e.UserID)
			if err != nil {
				return err
			}
			e.accounts = map[string]store.MailAccount{}
			for _, a := range accs {
				e.accounts[a.ID] = a
			}
			e.boxes = map[string]store.Mailbox{}
			for _, b := range boxes {
				if e.Scope.Allows(b.AccountID, b.ID) {
					e.boxes[b.ID] = b
				}
			}
			return nil
		})
	})
	return e.loadErr
}

func folderName(b store.Mailbox) string {
	if b.Delimiter != "" && b.Delimiter != "/" {
		return strings.ReplaceAll(b.Name, b.Delimiter, "/")
	}
	return b.Name
}

func (e *Env) folder(id string) string {
	if b, ok := e.boxes[id]; ok {
		return folderName(b)
	}
	return ""
}

func (e *Env) account(id string) string {
	if a, ok := e.accounts[id]; ok {
		return a.Email
	}
	return ""
}

// Refs numbers the messages the tools return, so an answer can cite them
// as [1], [2] … and the caller can map the numbers back to messages.
type Refs struct {
	mu   sync.Mutex
	list []Source
	byID map[string]int
}

// Source is a numbered message, as shown to the user under an answer.
type Source struct {
	Ref         int       `json:"ref"`
	ID          string    `json:"id"`
	Subject     string    `json:"subject"`
	FromName    string    `json:"from_name"`
	FromAddress string    `json:"from_address"`
	Date        time.Time `json:"date"`
}

// Add returns the number of a message, giving it the next one if new.
func (r *Refs) Add(s Source) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byID == nil {
		r.byID = map[string]int{}
	}
	if n, ok := r.byID[s.ID]; ok {
		return n
	}
	s.Ref = len(r.list) + 1
	r.list = append(r.list, s)
	r.byID[s.ID] = s.Ref
	return s.Ref
}

// Get returns message number n.
func (r *Refs) Get(n int) (Source, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n < 1 || n > len(r.list) {
		return Source{}, false
	}
	return r.list[n-1], true
}

// Lookup returns a message by id, if it has a number.
func (r *Refs) Lookup(id string) (Source, bool) {
	r.mu.Lock()
	n, ok := r.byID[id]
	r.mu.Unlock()
	if !ok {
		return Source{}, false
	}
	return r.Get(n)
}

func (e *Env) ref(m store.MessageSummary) int {
	if e.Refs == nil {
		return 0
	}
	return e.Refs.Add(Source{ID: m.ID, Subject: m.Subject, FromName: m.FromName, FromAddress: m.FromAddress, Date: m.SortDate})
}

// ArgError is a problem with a tool's input, in words for the model.
type ArgError struct{ Msg string }

func (e *ArgError) Error() string { return e.Msg }

func argErr(format string, a ...any) error { return &ArgError{fmt.Sprintf(format, a...)} }

// Tool is one tool: its name, description and JSON Schema for its input.
type Tool struct {
	Name        string
	Title       string
	Description string
	Input       map[string]any
	Write       bool // changes mail: offered and run only with Env.AllowWrite
	run         func(ctx context.Context, e *Env, args json.RawMessage) (any, error)
}

// Tools lists the read-only tools of the Ask AI assistant, in the order they
// are offered.
func Tools() []Tool { return tools }

// Available lists every tool a client may use: the read tools, and the write
// tools when the user allows changes.
func Available(allowWrite bool) []Tool {
	out := append(append([]Tool{}, tools...), readTools...)
	if allowWrite {
		out = append(out, writeTools...)
	}
	return out
}

// IsWriteTool reports whether name is a tool that changes mail.
func IsWriteTool(name string) bool {
	for _, t := range writeTools {
		if t.Name == name {
			return true
		}
	}
	return false
}

// Call runs a tool. An *ArgError is meant for the model (bad input, unknown
// message); other errors are failures of MailDaemon.
func Call(ctx context.Context, e *Env, name string, args json.RawMessage) (any, error) {
	for _, t := range Available(e.AllowWrite) {
		if t.Name == name {
			if len(args) == 0 || string(args) == "null" {
				args = json.RawMessage("{}")
			}
			if err := e.load(ctx); err != nil {
				return nil, err
			}
			return t.run(ctx, e, args)
		}
	}
	return nil, argErr("There is no tool named %q.", name)
}

func decodeArgs(args json.RawMessage, v any) error {
	d := json.NewDecoder(strings.NewReader(string(args)))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return argErr("Invalid arguments: %v", err)
	}
	return nil
}

// ---- filters ----

// Filter selects messages; all given conditions must hold.
type Filter struct {
	Query         string `json:"query,omitempty"`
	From          string `json:"from,omitempty"`
	To            string `json:"to,omitempty"`
	Folder        string `json:"folder,omitempty"`
	Account       string `json:"account,omitempty"`
	Tag           string `json:"tag,omitempty"`
	After         string `json:"after,omitempty"`
	Before        string `json:"before,omitempty"`
	Unread        *bool  `json:"unread,omitempty"`
	Starred       *bool  `json:"starred,omitempty"`
	HasAttachment *bool  `json:"has_attachment,omitempty"`
	Importance    string `json:"importance,omitempty"`
}

var filterSchema = map[string]any{
	"query":          prop("string", "Words that must all appear in the subject, sender or text; other forms of a word match too ('invoice' finds 'invoices'). Leave out to match any text."),
	"from":           prop("string", "Part of the sender's name or address, such as 'anna' or 'example.com'."),
	"to":             prop("string", "Part of a recipient's (To or Cc) name or address."),
	"folder":         prop("string", "A folder name (such as 'INBOX' or 'Archive/2025') or id, from list_folders."),
	"account":        prop("string", "An account's email address or id, from list_folders."),
	"tag":            prop("string", "A tag the messages have."),
	"after":          prop("string", "Only messages on or after this date, YYYY-MM-DD."),
	"before":         prop("string", "Only messages before this date (not including it), YYYY-MM-DD."),
	"unread":         prop("boolean", "true for unread messages only, false for read ones only."),
	"starred":        prop("boolean", "true for starred messages only, false for unstarred ones only."),
	"has_attachment": prop("boolean", "true for messages with attachments only."),
	"importance":     map[string]any{"type": "string", "enum": []string{"high", "normal", "low"}, "description": "Only messages of this importance."},
}

func prop(typ, desc string) map[string]any { return map[string]any{"type": typ, "description": desc} }

func schema(extra map[string]any, required ...string) map[string]any {
	props := map[string]any{}
	for k, v := range filterSchema {
		props[k] = v
	}
	for k, v := range extra {
		props[k] = v
	}
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// Words splits a query into search words, letters and digits only,
// shortened to stems ("invoices" finds "invoice" too).
func Words(q string) []string {
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(q), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(out) < 12 {
			out = append(out, Stem(w))
		}
	}
	return out
}

func (e *Env) date(field, s string) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	t, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(s), e.loc())
	if err != nil {
		return nil, argErr("%s must be a date as YYYY-MM-DD.", field)
	}
	return &t, nil
}

// Options turns a filter into store options, resolving folder and account
// names. It returns an *ArgError for names it cannot resolve.
func (e *Env) Options(ctx context.Context, f Filter) (store.ListOptions, error) {
	if err := e.load(ctx); err != nil {
		return store.ListOptions{}, err
	}
	return e.options(f)
}

func (e *Env) options(f Filter) (store.ListOptions, error) {
	o := store.ListOptions{Scope: e.Scope, From: strings.TrimSpace(f.From), To: strings.TrimSpace(f.To),
		Tag: strings.ToLower(strings.TrimSpace(f.Tag)), Words: Words(f.Query), Unread: f.Unread, Starred: f.Starred}
	if f.HasAttachment != nil && *f.HasAttachment {
		o.Attachments = true
	}
	var err error
	if o.Since, err = e.date("after", f.After); err != nil {
		return o, err
	}
	if o.Until, err = e.date("before", f.Before); err != nil {
		return o, err
	}
	switch f.Importance {
	case "":
	case "high", "normal", "low":
		v := map[string]int{"high": 1, "normal": 0, "low": -1}[f.Importance]
		o.Importance = &v
	default:
		return o, argErr("importance must be high, normal or low.")
	}
	if a := strings.TrimSpace(f.Account); a != "" {
		if o.AccountID, err = e.accountByName(a); err != nil {
			return o, err
		}
	}
	if name := strings.TrimSpace(f.Folder); name != "" {
		box, err := e.folderByName(name, o.AccountID)
		if err != nil {
			return o, err
		}
		o.MailboxID = box.ID
	}
	return o, nil
}

// accountByName finds one of the user's accounts by id, email address or name.
func (e *Env) accountByName(name string) (string, error) {
	for id, acc := range e.accounts {
		if id == name || strings.EqualFold(acc.Email, name) || strings.EqualFold(acc.Name, name) {
			return id, nil
		}
	}
	return "", argErr("There is no account %q. Use list_folders to see the accounts.", name)
}

// folderByName finds the one folder the assistant may use with this name, id
// or role, in one account when accountID is given.
func (e *Env) folderByName(name, accountID string) (store.Mailbox, error) {
	var match []store.Mailbox
	for _, b := range e.boxes {
		if accountID != "" && b.AccountID != accountID {
			continue
		}
		if b.ID == name || strings.EqualFold(folderName(b), name) || strings.EqualFold(b.Name, name) || strings.EqualFold(b.Role, name) {
			match = append(match, b)
		}
	}
	switch len(match) {
	case 0:
		return store.Mailbox{}, argErr("There is no folder %q the assistant may use. Use list_folders to see the folders.", name)
	case 1:
		return match[0], nil
	}
	return store.Mailbox{}, argErr("Several accounts have a folder %q; give the account too (or the folder's id from list_folders).", name)
}

// message loads a message the assistant may use. An unknown id, or a message
// outside the user's AI access setting, is an *ArgError.
func (e *Env) message(ctx context.Context, id string) (*store.MessageDetail, error) {
	var d *store.MessageDetail
	err := e.tx(ctx, func(tx *store.Tx) (err error) {
		d, err = tx.MessageByID(strings.TrimSpace(id))
		return err
	})
	if isMissing(err) {
		return nil, argErr("There is no message with id %q.", id)
	}
	if err != nil {
		return nil, err
	}
	if !e.Scope.Allows(d.AccountID, d.MailboxID) {
		return nil, argErr("This message is outside the mail the assistant may use.")
	}
	return d, nil
}

// isMissing reports a lookup of an id that does not exist (or is not a uuid).
func isMissing(err error) bool {
	return errors.Is(err, store.ErrNotFound) || err != nil && strings.Contains(err.Error(), "invalid input syntax for type uuid")
}

// ---- results ----

// Header is a message as listed, without its text.
type Header struct {
	Ref         int      `json:"ref,omitempty"`
	ID          string   `json:"id"`
	Date        string   `json:"date"`
	From        string   `json:"from"`
	Subject     string   `json:"subject"`
	Folder      string   `json:"folder,omitempty"`
	Account     string   `json:"account,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Unread      bool     `json:"unread,omitempty"`
	Starred     bool     `json:"starred,omitempty"`
	Importance  string   `json:"importance,omitempty"`
	Attachments bool     `json:"has_attachments,omitempty"`
	Snippet     string   `json:"snippet,omitempty"`
}

func sender(name, addr string) string {
	if name != "" && !strings.EqualFold(name, addr) {
		return name + " <" + addr + ">"
	}
	return addr
}

func cut(s string, n int) (string, bool) {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r), false
	}
	return string(r[:n]), true
}

func (e *Env) header(m store.MessageSummary, snippet bool) Header {
	h := Header{Ref: e.ref(m), ID: m.ID, Date: m.SortDate.In(e.loc()).Format("2006-01-02 15:04"),
		From: sender(m.FromName, m.FromAddress), Subject: m.Subject, Folder: e.folder(m.MailboxID),
		Tags: m.Tags, Unread: !m.Seen, Starred: m.Starred, Attachments: m.HasAttachments}
	if len(e.accounts) > 1 {
		h.Account = e.account(m.AccountID)
	}
	switch m.Importance {
	case 1:
		h.Importance = "high"
	case -1:
		h.Importance = "low"
	}
	if snippet {
		h.Snippet, _ = cut(m.Snippet, snippetChars)
	}
	return h
}

// list counts the messages o matches and returns one page of them.
func (e *Env) list(ctx context.Context, o store.ListOptions, snippets bool) (int, []Header, error) {
	var total int
	list := []Header{}
	err := e.tx(ctx, func(tx *store.Tx) (err error) {
		if total, err = tx.CountMessages(e.UserID, o); err != nil || o.Offset >= total {
			return err
		}
		msgs, _, err := tx.ListMessages(e.UserID, o)
		for _, m := range msgs {
			list = append(list, e.header(m, snippets))
		}
		return err
	})
	return total, list, err
}

// Search finds messages for a filter, newest first: the total and at most
// limit of them. It is the search_messages tool for callers in Go.
func (e *Env) Search(ctx context.Context, f Filter, limit int, snippets bool) (int, []Header, error) {
	if err := e.load(ctx); err != nil {
		return 0, nil, err
	}
	o, err := e.options(f)
	if err != nil {
		return 0, nil, err
	}
	o.Limit = limit
	return e.list(ctx, o, snippets)
}

func sortedBoxes(m map[string]store.Mailbox) []store.Mailbox {
	out := make([]store.Mailbox, 0, len(m))
	for _, b := range m {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AccountID != out[j].AccountID {
			return out[i].AccountID < out[j].AccountID
		}
		return strings.ToLower(folderName(out[i])) < strings.ToLower(folderName(out[j]))
	})
	return out
}

// ---- tools ----

type searchArgs struct {
	Filter
	Limit       int   `json:"limit,omitempty"`
	Offset      int   `json:"offset,omitempty"`
	OldestFirst bool  `json:"oldest_first,omitempty"`
	Snippets    *bool `json:"snippets,omitempty"`
}

type countArgs struct {
	Filter
	GroupBy string `json:"group_by,omitempty"`
}

type readArgs struct {
	ID       string `json:"id"`
	MaxChars int    `json:"max_chars,omitempty"`
}

var tools = []Tool{
	{
		Name:  "search_messages",
		Title: "Search messages",
		Description: "Find email messages by words, sender, recipient, folder, tag, date and flags. Returns the number of matches and a page of " +
			"them (newest first) with date, sender, subject, folder and a short snippet, but not the full text: use read_message for that. " +
			"Use count_messages instead when only numbers are needed.",
		Input: schema(map[string]any{
			"limit":        map[string]any{"type": "integer", "minimum": 1, "maximum": maxList, "description": fmt.Sprintf("How many messages to return (default %d, at most %d).", defaultList, maxList)},
			"offset":       map[string]any{"type": "integer", "minimum": 0, "maximum": maxOffset, "description": "Skip this many matches, for the next page."},
			"oldest_first": prop("boolean", "List the oldest matches first."),
			"snippets":     prop("boolean", "Include a short snippet of each message's text (default true)."),
		}),
		run: func(ctx context.Context, e *Env, raw json.RawMessage) (any, error) {
			var a searchArgs
			if err := decodeArgs(raw, &a); err != nil {
				return nil, err
			}
			if a.Limit <= 0 {
				a.Limit = defaultList
			}
			if a.Limit > maxList || a.Offset < 0 || a.Offset > maxOffset {
				return nil, argErr("limit must be 1 to %d and offset 0 to %d.", maxList, maxOffset)
			}
			o, err := e.options(a.Filter)
			if err != nil {
				return nil, err
			}
			o.Asc, o.Limit, o.Offset = a.OldestFirst, a.Limit, a.Offset
			total, list, err := e.list(ctx, o, a.Snippets == nil || *a.Snippets)
			if err != nil {
				return nil, err
			}
			return map[string]any{"total": total, "offset": a.Offset, "messages": list}, nil
		},
	},
	{
		Name:  "count_messages",
		Title: "Count messages",
		Description: "Count the email messages a filter matches, optionally grouped by sender, month, folder, account or tag (largest groups " +
			"first; months newest first). Exact, and much cheaper than listing messages: use it for questions like 'how many' or 'who " +
			"sends me the most'.",
		Input: schema(map[string]any{
			"group_by": map[string]any{"type": "string", "enum": []string{"sender", "month", "folder", "account", "tag"}, "description": "Group the count."},
		}),
		run: func(ctx context.Context, e *Env, raw json.RawMessage) (any, error) {
			var a countArgs
			if err := decodeArgs(raw, &a); err != nil {
				return nil, err
			}
			o, err := e.options(a.Filter)
			if err != nil {
				return nil, err
			}
			switch a.GroupBy {
			case "", "sender", "month", "folder", "account", "tag":
			default:
				return nil, argErr("group_by must be sender, month, folder, account or tag.")
			}
			var total int
			var groups []store.GroupCount
			err = e.tx(ctx, func(tx *store.Tx) error {
				if total, err = tx.CountMessages(e.UserID, o); err != nil {
					return err
				}
				if a.GroupBy != "" {
					groups, err = tx.CountBy(e.UserID, o, a.GroupBy, e.loc(), maxGroups)
				}
				return err
			})
			if err != nil {
				return nil, err
			}
			out := map[string]any{"total": total}
			if a.GroupBy != "" {
				for i := range groups {
					switch a.GroupBy {
					case "folder":
						id := groups[i].Key
						groups[i].Key = e.folder(id)
						if len(e.accounts) > 1 {
							groups[i].Key += " (" + e.account(e.boxes[id].AccountID) + ")"
						}
					case "account":
						groups[i].Key = e.account(groups[i].Key)
					}
				}
				out["groups"] = groups
				if len(groups) == maxGroups {
					out["note"] = fmt.Sprintf("Only the %d largest groups are shown.", maxGroups)
				}
			}
			return out, nil
		},
	},
	{
		Name:        "read_message",
		Title:       "Read a message",
		Description: "Read one email message: its senders, recipients, date, subject, tags and text. The id comes from search_messages.",
		Input: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id":        prop("string", "The message's id."),
				"max_chars": map[string]any{"type": "integer", "minimum": 500, "maximum": maxRead, "description": fmt.Sprintf("How much of the text to return (default %d).", defaultRead)},
			},
			"required":             []string{"id"},
			"additionalProperties": false,
		},
		run: func(ctx context.Context, e *Env, raw json.RawMessage) (any, error) {
			var a readArgs
			if err := decodeArgs(raw, &a); err != nil {
				return nil, err
			}
			if a.MaxChars == 0 {
				a.MaxChars = defaultRead
			}
			if a.MaxChars < 500 || a.MaxChars > maxRead {
				return nil, argErr("max_chars must be 500 to %d.", maxRead)
			}
			d, err := e.message(ctx, a.ID)
			if err != nil {
				return nil, err
			}
			text, truncated := cut(d.TextBody, a.MaxChars)
			addrs := map[string][]string{}
			for _, x := range d.Addresses {
				addrs[x.Field] = append(addrs[x.Field], sender(x.Name, x.Address))
			}
			out := map[string]any{"message": e.header(d.MessageSummary, false), "to": addrs["to"], "cc": addrs["cc"], "text": text}
			if r := addrs["reply-to"]; len(r) > 0 {
				out["reply_to"] = r
			}
			if truncated {
				out["truncated"] = true
			}
			return out, nil
		},
	},
	{
		Name:        "list_folders",
		Title:       "List folders and tags",
		Description: "List the mail accounts, their folders (with message and unread counts) and the tags in use.",
		Input:       map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		run: func(ctx context.Context, e *Env, raw json.RawMessage) (any, error) {
			if err := decodeArgs(raw, &struct{}{}); err != nil {
				return nil, err
			}
			type folder struct {
				ID     string `json:"id"`
				Name   string `json:"name"`
				Role   string `json:"role,omitempty"`
				Total  int    `json:"total"`
				Unread int    `json:"unread"`
			}
			type account struct {
				ID      string   `json:"id"`
				Email   string   `json:"email"`
				Name    string   `json:"name,omitempty"`
				Folders []folder `json:"folders"`
			}
			var tags []store.TagCount
			if err := e.tx(ctx, func(tx *store.Tx) (err error) {
				tags, err = tx.UserTags(e.UserID)
				return err
			}); err != nil {
				return nil, err
			}
			byAcc := map[string]*account{}
			var accs []*account
			for _, b := range sortedBoxes(e.boxes) {
				a := byAcc[b.AccountID]
				if a == nil {
					acc := e.accounts[b.AccountID]
					a = &account{ID: acc.ID, Email: acc.Email, Name: acc.Name}
					byAcc[b.AccountID] = a
					accs = append(accs, a)
				}
				a.Folders = append(a.Folders, folder{b.ID, folderName(b), b.Role, b.Total, b.Unseen})
			}
			if len(tags) > 100 {
				tags = tags[:100]
			}
			return map[string]any{"accounts": accs, "tags": tags}, nil
		},
	},
}
