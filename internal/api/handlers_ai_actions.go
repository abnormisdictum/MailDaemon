package api

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/actions"
	"github.com/abnormisdictum/maildaemon/internal/rules"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// The AI assistant can propose changes: a rule, or a one-time change to
// existing mail. The model only writes a proposal; MailDaemon validates it
// against the administrators' permissions and the user's AI access, shows
// a preview with examples, and changes nothing until the user confirms.
// What is executed is the stored, validated proposal, never text from the
// browser or the model.

const outsideScope = "This message is outside the mail you allow the AI assistant to use. You can change that in your AI settings."

// aiPermissions are what the administrators allow the AI to do.
type aiPermissions struct {
	Actions, Delete, Rules, AutoTag bool
}

// aiPolicy combines the platform's and the organization's AI permissions:
// both must allow an action.
func (s *Server) aiPolicy(ctx context.Context, tenantID string) (aiPermissions, error) {
	var p aiPermissions
	err := s.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		get := func(key string) (bool, error) {
			a, err := s.settings.Bool(tx, settings.Platform, "", key)
			if err != nil || !a || tenantID == "" {
				return false, err
			}
			return s.settings.Bool(tx, settings.Tenant, tenantID, key)
		}
		var err error
		for key, dst := range map[string]*bool{"ai.allow_actions": &p.Actions, "ai.allow_delete": &p.Delete,
			"ai.allow_rules": &p.Rules, "ai.allow_auto_tag": &p.AutoTag} {
			if *dst, err = get(key); err != nil {
				return err
			}
		}
		return nil
	})
	return p, err
}

// aiScope is the mail the AI may use for this request: the user's AI access
// setting, narrowed to one account or folder if the request names one.
// nil means all mail.
func (s *Server) aiScope(r *http.Request, accountID, mailboxID string) (*store.MailScope, error) {
	p := current(r)
	var prefs *store.Prefs
	var mb *store.Mailbox
	err := s.withMail(r, func(tx *store.Tx) (err error) {
		if prefs, err = tx.UserPrefs(p.User.ID, p.User.TenantID); err != nil {
			return err
		}
		if mailboxID != "" {
			if mb, err = tx.MailboxByID(mailboxID); err != nil {
				return badRequest("mailbox_id", "The chosen folder does not exist.")
			}
		} else if accountID != "" {
			if _, err = tx.MailAccountByID(accountID); err != nil {
				return badRequest("account_id", "The chosen account does not exist.")
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	allowed := &prefs.AIScope
	switch {
	case mb != nil:
		if !allowed.Allows(mb.AccountID, mb.ID) {
			return nil, forbidden("This folder is outside the mail you allow the AI assistant to use.")
		}
		return &store.MailScope{Mailboxes: []string{mb.ID}}, nil
	case accountID != "":
		if allowed.All() || contains(allowed.Accounts, accountID) {
			return &store.MailScope{Accounts: []string{accountID}}, nil
		}
		// Only some folders of this account are allowed.
		var boxes []store.Mailbox
		if err := s.withMail(r, func(tx *store.Tx) (err error) {
			boxes, err = tx.ListMailboxes(p.User.ID)
			return err
		}); err != nil {
			return nil, err
		}
		narrowed := &store.MailScope{}
		for _, b := range boxes {
			if b.AccountID == accountID && contains(allowed.Mailboxes, b.ID) {
				narrowed.Mailboxes = append(narrowed.Mailboxes, b.ID)
			}
		}
		if narrowed.All() {
			return nil, forbidden("This account is outside the mail you allow the AI assistant to use.")
		}
		return narrowed, nil
	}
	if allowed.All() {
		return nil, nil
	}
	return allowed, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// toolPrompt tells the model how to propose changes, or "" when the AI may
// not change anything.
func (s *Server) toolPrompt(r *http.Request, pol aiPermissions, scope *store.MailScope) (string, error) {
	if !pol.Actions && !pol.Rules {
		return "", nil
	}
	p := current(r)
	var folders []string
	var tags []store.TagCount
	err := s.withMail(r, func(tx *store.Tx) error {
		boxes, err := tx.ListMailboxes(p.User.ID)
		if err != nil {
			return err
		}
		names, err := s.folderNames(tx, p.User.ID)
		if err != nil {
			return err
		}
		for _, b := range boxes {
			if scope.Allows(b.AccountID, b.ID) && len(folders) < 200 {
				folders = append(folders, b.ID+": "+names(b.ID))
			}
		}
		tags, err = tx.UserTags(p.User.ID)
		return err
	})
	if err != nil {
		return "", err
	}
	var tagNames []string
	for i, t := range tags {
		if i >= 40 {
			break
		}
		tagNames = append(tagNames, t.Tag)
	}
	var kinds, acts []string
	if pol.Actions {
		kinds = append(kinds, `"once" changes existing mail one time`)
	}
	if pol.Rules {
		kinds = append(kinds, `"rule" saves a rule that also sorts future mail (set apply_to_existing to also apply it to existing mail now)`)
	}
	for _, t := range []string{"seen", "unseen", "star", "unstar", "importance", "tag", "untag", "move", "delete"} {
		if t == "delete" && !pol.Delete {
			continue
		}
		acts = append(acts, t+" ("+actions.Types[t]+")")
	}
	var b strings.Builder
	b.WriteString("\n\nYou can also propose changes to the user's mail. Only when the user asks you to organize, sort, mark, star, tag, move")
	if pol.Delete {
		b.WriteString(", delete")
	}
	if pol.Rules {
		b.WriteString(" mail, or to create a rule")
	} else {
		b.WriteString(" mail")
	}
	b.WriteString(", first explain in one or two sentences what will happen, then end your answer with exactly one JSON code block, for example:\n" +
		"```json\n" + `{"proposal": "once", "name": "Tag newsletters", "match_all": true, "conditions": [{"field": "from", "op": "contains", "value": "newsletter"}], "actions": [{"type": "tag", "tags": ["newsletters"]}], "apply_to_existing": true}` + "\n```\n" +
		"proposal: " + strings.Join(kinds, "; ") + ".\n" +
		"Condition fields and operators: from, to, subject, body, any (contains, not_contains, is, is_not, starts_with, ends_with); tag (is, is_not); " +
		"has_attachment and starred (is, value \"true\" or \"false\"); importance (is, value \"-1\", \"0\" or \"1\"); folder (is, is_not, value a folder id); size_kb (greater, less).\n" +
		"Action types: " + strings.Join(acts, "; ") + ". Fields: importance (number), tags (list), mailbox_id (a folder id of the same account), from_server (delete only).\n" +
		"Folders (id: account / name):\n" + strings.Join(folders, "\n") + "\n")
	if len(tagNames) > 0 {
		b.WriteString("Tags in use: " + strings.Join(tagNames, ", ") + "\n")
	}
	b.WriteString("MailDaemon then shows the user a preview with examples and asks them to confirm; nothing changes before that. " +
		"Never say that a change has been made. For questions that do not ask for a change, do not write a JSON block.")
	return b.String(), nil
}

// proposal is a validated change waiting for the user's confirmation.
type proposal struct {
	userID, tenantID string
	kind             string // "rule" or "once"
	rule             *rules.Rule
	applyExisting    bool
	scope            *store.MailScope
}

// proposalView is what the user sees before confirming.
type proposalView struct {
	ID              string    `json:"id,omitempty"`
	Kind            string    `json:"kind"`
	Name            string    `json:"name"`
	Description     string    `json:"description"`
	ApplyToExisting bool      `json:"apply_to_existing"`
	Matched         int       `json:"matched"`
	Scanned         int       `json:"scanned"`
	Examples        []example `json:"examples"`
	Error           string    `json:"error,omitempty"` // why it cannot be done
}

type modelProposal struct {
	Proposal        string            `json:"proposal"`
	Name            string            `json:"name"`
	AccountID       string            `json:"account_id"`
	MatchAll        *bool             `json:"match_all"`
	Conditions      []rules.Condition `json:"conditions"`
	Actions         []actions.Action  `json:"actions"`
	ApplyToExisting bool              `json:"apply_to_existing"`
}

var jsonBlock = regexp.MustCompile("(?s)```(?:json)?\\s*(\\{.*?\\})\\s*```")

// makeProposal finds a proposal in the model's answer. It returns the
// answer without the JSON and the proposal (nil if there is none).
func (s *Server) makeProposal(r *http.Request, answer string, pol aiPermissions, scope *store.MailScope) (string, *proposalView) {
	blocks := jsonBlock.FindAllStringSubmatchIndex(answer, -1)
	if len(blocks) == 0 {
		return answer, nil
	}
	last := blocks[len(blocks)-1]
	var mp modelProposal
	if err := json.Unmarshal([]byte(answer[last[2]:last[3]]), &mp); err != nil || mp.Proposal == "" {
		return answer, nil
	}
	text := strings.TrimSpace(answer[:last[0]] + answer[last[1]:])
	view := &proposalView{Kind: mp.Proposal, Name: mp.Name, ApplyToExisting: mp.ApplyToExisting || mp.Proposal == "once", Examples: []example{}}
	rule := &rules.Rule{Conds: mp.Conditions, Acts: mp.Actions}
	rule.Name, rule.AccountID, rule.Enabled, rule.MatchAll = mp.Name, mp.AccountID, true, true
	if strings.TrimSpace(rule.Name) == "" {
		rule.Name = "Rule from the assistant"
	}
	if mp.MatchAll != nil {
		rule.MatchAll = *mp.MatchAll
	}
	if reason := s.checkProposal(mp.Proposal, rule, pol, scope, s.accountOf(r)); reason != "" {
		view.Error = reason
		return text, view
	}
	pv, err := s.previewRule(r, rule, scope)
	if err != nil {
		view.Error = problemText(err)
		return text, view
	}
	view.Description, view.Matched, view.Scanned, view.Examples = pv.Description, pv.Matched, pv.Scanned, pv.Examples
	p := current(r)
	id, err := s.proposals.put(proposal{userID: p.User.ID, tenantID: p.User.TenantID, kind: mp.Proposal, rule: rule,
		applyExisting: view.ApplyToExisting, scope: scope}, 30*time.Minute)
	if err != nil {
		view.Error = problemText(err)
		return text, view
	}
	view.ID = id
	return text, view
}

// checkProposal applies the permissions and the AI access to a proposal;
// it returns why it cannot be done, or "".
func (s *Server) checkProposal(kind string, rule *rules.Rule, pol aiPermissions, scope *store.MailScope, accountOf func(string) string) string {
	switch kind {
	case "rule":
		if !pol.Rules {
			return "Your administrator does not allow the assistant to create rules."
		}
	case "once":
		if !pol.Actions {
			return "Your administrator does not allow the assistant to change mail."
		}
	default:
		return "The assistant proposed something MailDaemon does not know (" + kind + ")."
	}
	for _, a := range rule.Acts {
		if a.Type == "delete" && !pol.Delete {
			return "Your administrator does not allow the assistant to delete mail."
		}
		if a.Type == "spam" || a.Type == "not_spam" {
			return "The assistant cannot decide what is spam. You can do that under Rules."
		}
		if a.Type != "delete" && !pol.Actions {
			return "Your administrator does not allow the assistant to change mail."
		}
	}
	if !scope.All() {
		for _, a := range rule.Acts {
			if a.Type == "move" && !scope.Allows(accountOf(a.MailboxID), a.MailboxID) {
				return "The assistant may only move mail into folders it is allowed to use."
			}
		}
		if kind == "rule" && !contains(scope.Accounts, rule.AccountID) && !namesScopedFolder(rule, scope) {
			return "Your AI access is limited to some accounts or folders, so a rule from the assistant must be limited to one of them."
		}
	}
	return ""
}

func namesScopedFolder(r *rules.Rule, scope *store.MailScope) bool {
	for _, c := range r.Conds {
		if c.Field == "folder" && c.Op == "is" && contains(scope.Mailboxes, c.Value) {
			return true
		}
	}
	return false
}

func problemText(err error) string {
	if p, ok := err.(*problem); ok {
		return p.Detail
	}
	return err.Error()
}

// executeProposal carries out a confirmed proposal.
func (s *Server) executeProposal(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	pr, ok := s.proposals.take(r.PathValue("id"))
	if !ok || pr.userID != p.User.ID || pr.tenantID != p.User.TenantID {
		return &problem{Status: http.StatusGone, Title: "Proposal expired", Code: "proposal_expired",
			Detail: "This proposal has expired or was already used. Ask the assistant again."}
	}
	// Permissions may have changed since the proposal was made.
	pol, err := s.aiPolicy(r.Context(), p.User.TenantID)
	if err != nil {
		return err
	}
	if reason := s.checkProposal(pr.kind, pr.rule, pol, pr.scope, s.accountOf(r)); reason != "" {
		return forbidden(reason)
	}
	out := map[string]any{}
	if pr.kind == "rule" {
		saved, err := s.saveRule(r, "", pr.rule, "ai")
		if err != nil {
			return err
		}
		out["rule"] = saved
	}
	if pr.applyExisting {
		res, err := s.runOnExisting(r, pr.rule, pr.scope)
		if err != nil {
			return err
		}
		out["outcome"] = res
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) discardProposal(w http.ResponseWriter, r *http.Request) error {
	// Discarding is idempotent and says nothing about whether the id
	// exists; another user's proposal is kept.
	u := current(r).User
	s.proposals.update(r.PathValue("id"), func(p *proposal) bool { return p.userID != u.ID || p.tenantID != u.TenantID })
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// accountOf returns a function giving the account of one of the user's
// folders ("" if unknown).
func (s *Server) accountOf(r *http.Request) func(string) string {
	return func(mailboxID string) string {
		var mb *store.Mailbox
		if err := s.withMail(r, func(tx *store.Tx) (err error) {
			mb, err = tx.MailboxByID(mailboxID)
			return err
		}); err != nil {
			return ""
		}
		return mb.AccountID
	}
}
