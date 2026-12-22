// Package rules sorts mail: a rule has conditions on a message and actions
// to take when they match. Rules run on new mail as it is downloaded, and
// on existing mail when the user asks.
//
// Rules run automatically only on new mail that arrives in an inbox (or in
// a folder the rule names) and is dated after the rule was made, so turning
// on a rule, or downloading an old mailbox for the first time, never
// rearranges old mail by surprise. Running a rule on existing mail is an
// explicit action with a preview.
package rules

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/actions"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Condition tests one property of a message.
type Condition struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value string `json:"value"`
}

// Fields lists what conditions can test, with the operators each allows.
var Fields = map[string][]string{
	"from":           textOps, // sender name and address
	"to":             textOps, // To and Cc recipients
	"subject":        textOps,
	"body":           textOps,
	"any":            textOps, // sender, recipients, subject or body
	"tag":            {"is", "is_not"},
	"has_attachment": {"is"}, // value "true" or "false"
	"starred":        {"is"},
	"importance":     {"is"}, // value -1, 0 or 1
	"folder":         {"is", "is_not"},
	"size_kb":        {"greater", "less"},
}

var textOps = []string{"contains", "not_contains", "is", "is_not", "starts_with", "ends_with"}

// spamAction reports an action that says whether mail is spam.
func spamAction(t string) bool { return t == "spam" || t == "not_spam" }

// Rule is a parsed rule.
type Rule struct {
	store.Rule
	Conds []Condition      `json:"-"`
	Acts  []actions.Action `json:"-"`
}

// Spam reports a spam rule: one that says whether mail is spam, and does
// nothing else. The spam filter asks these first; the engine leaves them out.
func (r *Rule) Spam() bool { return len(r.Acts) == 1 && spamAction(r.Acts[0].Type) }

// IsSpam is a spam rule's answer for the mail it matches.
func (r *Rule) IsSpam() bool { return r.Acts[0].Type == "spam" }

// Error is an invalid rule; its message is for the user.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func fail(format string, a ...any) error { return &Error{fmt.Sprintf(format, a...)} }

// Parse reads a stored rule.
func Parse(sr store.Rule) (*Rule, error) {
	r := &Rule{Rule: sr}
	if err := json.Unmarshal(sr.Conditions, &r.Conds); err != nil {
		return nil, fail("The conditions are not valid.")
	}
	if err := json.Unmarshal(sr.Actions, &r.Acts); err != nil {
		return nil, fail("The actions are not valid.")
	}
	return r, nil
}

const (
	maxConds   = 20
	maxActs    = 10
	maxValue   = 500
	maxNameLen = 100
)

// Validate checks a rule and normalizes it; it then stores the canonical
// JSON in Conditions and Actions.
func (r *Rule) Validate() error {
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" || len([]rune(r.Name)) > maxNameLen {
		return fail("Give the rule a name of 1 to %d characters.", maxNameLen)
	}
	if len(r.Conds) == 0 {
		return fail("Add at least one condition.")
	}
	if len(r.Conds) > maxConds || len(r.Acts) > maxActs {
		return fail("A rule can have at most %d conditions and %d actions.", maxConds, maxActs)
	}
	for i := range r.Conds {
		c := &r.Conds[i]
		ops, ok := Fields[c.Field]
		if !ok {
			return fail("Unknown condition field %q.", c.Field)
		}
		if !contains(ops, c.Op) {
			return fail("The condition on %s cannot use %q.", c.Field, c.Op)
		}
		c.Value = strings.TrimSpace(c.Value)
		if len([]rune(c.Value)) > maxValue {
			return fail("A condition value can be at most %d characters.", maxValue)
		}
		switch c.Field {
		case "has_attachment", "starred":
			if c.Value != "true" && c.Value != "false" {
				return fail("The %s condition needs true or false.", c.Field)
			}
		case "importance":
			if c.Value != "-1" && c.Value != "0" && c.Value != "1" {
				return fail("The importance condition needs -1, 0 or 1.")
			}
		case "size_kb":
			if n, err := strconv.Atoi(c.Value); err != nil || n < 0 {
				return fail("The size condition needs a number of kilobytes.")
			}
		case "tag":
			tags, err := actions.NormalizeTags([]string{c.Value})
			if err != nil || len(tags) != 1 {
				return fail("The tag condition needs one valid tag.")
			}
			c.Value = tags[0]
		default:
			if c.Value == "" {
				return fail("The condition on %s needs a value.", c.Field)
			}
		}
	}
	if len(r.Acts) == 0 {
		return fail("Add at least one action.")
	}
	for i := range r.Acts {
		if err := r.Acts[i].Validate(); err != nil {
			return fail("%s", err.Error())
		}
		if spamAction(r.Acts[i].Type) && len(r.Acts) > 1 {
			return fail("A spam rule says only whether mail is spam. Make another rule for other actions.")
		}
	}
	r.Conditions, _ = json.Marshal(r.Conds)
	r.Actions, _ = json.Marshal(r.Acts)
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Matches reports whether a message meets the rule's conditions.
func (r *Rule) Matches(m *store.RuleMessage) bool {
	if r.AccountID != "" && r.AccountID != m.AccountID {
		return false
	}
	for _, c := range r.Conds {
		ok := c.matches(m)
		if r.MatchAll && !ok {
			return false
		}
		if !r.MatchAll && ok {
			return true
		}
	}
	return r.MatchAll
}

func (c Condition) matches(m *store.RuleMessage) bool {
	switch c.Field {
	case "from":
		return textMatch(c.Op, c.Value, m.FromName+" <"+m.FromAddress+">", m.FromAddress, m.FromName)
	case "to":
		return textMatch(c.Op, c.Value, append(append([]string{}, m.To...), m.Cc...)...)
	case "subject":
		return textMatch(c.Op, c.Value, m.Subject)
	case "body":
		return textMatch(c.Op, c.Value, m.Body)
	case "any":
		all := append([]string{m.FromName + " <" + m.FromAddress + ">", m.Subject, m.Body}, m.To...)
		return textMatch(c.Op, c.Value, append(all, m.Cc...)...)
	case "tag":
		return contains(m.Tags, c.Value) == (c.Op == "is")
	case "has_attachment":
		return m.HasAttachments == (c.Value == "true")
	case "starred":
		return m.Starred == (c.Value == "true")
	case "importance":
		return strconv.Itoa(m.Importance) == c.Value
	case "folder":
		return (m.MailboxID == c.Value) == (c.Op == "is")
	case "size_kb":
		n, _ := strconv.Atoi(c.Value)
		if c.Op == "greater" {
			return m.Size > n*1024
		}
		return m.Size < n*1024
	}
	return false
}

// textMatch compares case-insensitively. A positive operator matches if any
// of the texts matches; a negative one if none does.
func textMatch(op, want string, texts ...string) bool {
	want = strings.ToLower(want)
	any := func(f func(string) bool) bool {
		for _, t := range texts {
			if f(strings.ToLower(t)) {
				return true
			}
		}
		return false
	}
	switch op {
	case "contains":
		return any(func(t string) bool { return strings.Contains(t, want) })
	case "not_contains":
		return !any(func(t string) bool { return strings.Contains(t, want) })
	case "is":
		return any(func(t string) bool { return strings.TrimSpace(t) == want })
	case "is_not":
		return !any(func(t string) bool { return strings.TrimSpace(t) == want })
	case "starts_with":
		return any(func(t string) bool { return strings.HasPrefix(t, want) })
	case "ends_with":
		return any(func(t string) bool { return strings.HasSuffix(strings.TrimSpace(t), want) })
	}
	return false
}

// namesFolder reports whether the rule's conditions pick a folder.
func (r *Rule) namesFolder(mailboxID string) bool {
	for _, c := range r.Conds {
		if c.Field == "folder" && c.Op == "is" && c.Value == mailboxID {
			return true
		}
	}
	return false
}

// Describe says in words what a rule does.
func (r *Rule) Describe(folderName func(id string) string) string {
	var conds []string
	for _, c := range r.Conds {
		v := strconv.Quote(c.Value)
		switch c.Field {
		case "folder":
			v = "“" + folderName(c.Value) + "”"
		case "has_attachment", "starred", "importance", "size_kb":
			v = c.Value
		}
		conds = append(conds, c.Field+" "+strings.ReplaceAll(c.Op, "_", " ")+" "+v)
	}
	join := " and "
	if !r.MatchAll {
		join = " or "
	}
	var acts []string
	for _, a := range r.Acts {
		acts = append(acts, a.Describe(folderName))
	}
	return "When " + strings.Join(conds, join) + ": " + strings.Join(acts, ", then ") + "."
}

// ---- running rules ----

// Engine runs rules on new mail.
type Engine struct {
	Store *store.Store
	Log   *slog.Logger
	Kick  func() // wakes the sync worker after server changes were queued
}

// Outcome is what a rule run did.
type Outcome struct {
	Matched int      `json:"matched"`
	Changed int      `json:"changed"`
	Errors  []string `json:"errors"`
}

// Apply runs a rule's actions on one message, each action in its own
// transaction; it stops at the first failure (later actions may depend on
// it). It reports whether server changes were queued.
func Apply(ctx context.Context, st *store.Store, who actions.Actor, r *Rule, messageID string) (queued bool, err error) {
	for _, a := range r.Acts {
		var q bool
		err := st.Tx(ctx, store.UserScope(who.TenantID, who.UserID), func(tx *store.Tx) (err error) {
			q, err = actions.Apply(tx, who, messageID, a)
			return err
		})
		if err != nil {
			return queued, err
		}
		queued = queued || q
		if a.Type == "delete" {
			break
		}
	}
	return queued, nil
}

// Process runs a user's enabled rules on newly downloaded messages.
func (e *Engine) Process(ctx context.Context, who actions.Actor, ids []string) {
	if len(ids) == 0 {
		return
	}
	scope := store.UserScope(who.TenantID, who.UserID)
	var list []store.Rule
	var msgs []store.RuleMessage
	inbox := map[string]bool{}
	err := e.Store.Tx(ctx, scope, func(tx *store.Tx) (err error) {
		if list, err = tx.ListRules(who.UserID); err != nil || len(list) == 0 {
			return err
		}
		boxes, err := tx.ListMailboxes(who.UserID)
		if err != nil {
			return err
		}
		for _, b := range boxes {
			inbox[b.ID] = b.Role == "inbox"
		}
		msgs, err = tx.RuleMessages(who.UserID, ids, len(ids))
		return err
	})
	if err != nil || len(list) == 0 {
		if err != nil {
			e.Log.Error("loading rules failed", "user", who.UserID, "err", err)
		}
		return
	}
	var rules []*Rule
	for _, sr := range list {
		if !sr.Enabled {
			continue
		}
		r, err := Parse(sr)
		if err != nil || r.Spam() {
			continue
		}
		rules = append(rules, r)
	}
	queued := false
	for i := range msgs {
		m := &msgs[i]
		for _, r := range rules {
			if !inbox[m.MailboxID] && !r.namesFolder(m.MailboxID) {
				continue // rules sort incoming mail, not the rest of the backup
			}
			if m.Date.Before(r.CreatedAt.Add(-24 * time.Hour)) {
				continue // older than the rule: only "Run now" applies it
			}
			if !r.Matches(m) {
				continue
			}
			q, err := Apply(ctx, e.Store, who, r, m.ID)
			queued = queued || q
			if err != nil {
				e.Log.Info("rule action failed", "rule", r.Name, "message", m.ID, "err", err)
			}
			if r.Stop || hasDelete(r) {
				break
			}
			// A moved message keeps matching on its new folder.
			if moved := lastMove(r); moved != "" {
				m.MailboxID = moved
			}
		}
	}
	if queued && e.Kick != nil {
		e.Kick()
	}
}

func hasDelete(r *Rule) bool {
	for _, a := range r.Acts {
		if a.Type == "delete" {
			return true
		}
	}
	return false
}

func lastMove(r *Rule) string {
	id := ""
	for _, a := range r.Acts {
		if a.Type == "move" {
			id = a.MailboxID
		}
	}
	return id
}
