package api

import (
	"errors"
	"net/http"

	"github.com/abnormisdictum/maildaemon/internal/actions"
	"github.com/abnormisdictum/maildaemon/internal/rules"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Rules: sorting mail into folders, flags and tags.

type ruleRequest struct {
	Name       string            `json:"name"`
	AccountID  string            `json:"account_id"`
	Enabled    *bool             `json:"enabled"`
	MatchAll   *bool             `json:"match_all"`
	Conditions []rules.Condition `json:"conditions"`
	Actions    []actions.Action  `json:"actions"`
	Stop       bool              `json:"stop"`
}

func (req ruleRequest) rule() *rules.Rule {
	r := &rules.Rule{Conds: req.Conditions, Acts: req.Actions}
	r.Name, r.AccountID, r.Stop, r.Enabled, r.MatchAll = req.Name, req.AccountID, req.Stop, true, true
	if req.Enabled != nil {
		r.Enabled = *req.Enabled
	}
	if req.MatchAll != nil {
		r.MatchAll = *req.MatchAll
	}
	return r
}

func ruleProblem(err error) error {
	var re *rules.Error
	if errors.As(err, &re) {
		return badRequest("rule", re.Msg)
	}
	return err
}

// checkRule validates a rule and checks that every account and folder it
// names is the user's, and that moves stay within the rule's account.
func (s *Server) checkRule(tx *store.Tx, r *rules.Rule) error {
	if err := r.Validate(); err != nil {
		return ruleProblem(err)
	}
	if r.AccountID != "" {
		if _, err := tx.MailAccountByID(r.AccountID); err != nil {
			return badRequest("account_id", "The chosen account does not exist.")
		}
	}
	for _, c := range r.Conds {
		if c.Field == "folder" {
			if _, err := tx.MailboxByID(c.Value); err != nil {
				return badRequest("rule", "A folder in the conditions does not exist.")
			}
		}
	}
	for _, a := range r.Acts {
		if a.Type != "move" {
			continue
		}
		mb, err := tx.MailboxByID(a.MailboxID)
		if err != nil {
			return badRequest("rule", "The folder to move to does not exist.")
		}
		if mb.Local {
			return badRequest("rule", "Rules cannot move mail into folders that exist only in MailDaemon.")
		}
		if r.AccountID != "" && mb.AccountID != r.AccountID {
			return badRequest("rule", "The folder to move to belongs to another account than the rule.")
		}
	}
	return nil
}

// ruleView is a rule with its description.
type ruleView struct {
	store.Rule
	Description string `json:"description"`
}

func (s *Server) folderNames(tx *store.Tx, userID string) (func(string) string, error) {
	boxes, err := tx.ListMailboxes(userID)
	if err != nil {
		return nil, err
	}
	accounts, err := tx.ListMailAccounts(userID)
	if err != nil {
		return nil, err
	}
	acc := map[string]string{}
	for _, a := range accounts {
		acc[a.ID] = a.Name
	}
	names := map[string]string{}
	for _, b := range boxes {
		n := b.Name
		if b.Role == "inbox" {
			n = "Inbox"
		}
		names[b.ID] = acc[b.AccountID] + " / " + n
	}
	return func(id string) string {
		if n, ok := names[id]; ok {
			return n
		}
		return "a deleted folder"
	}, nil
}

func (s *Server) listRules(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	var out []ruleView
	err := s.withMail(r, func(tx *store.Tx) error {
		list, err := tx.ListRules(p.User.ID)
		if err != nil {
			return err
		}
		names, err := s.folderNames(tx, p.User.ID)
		if err != nil {
			return err
		}
		out = []ruleView{}
		for _, sr := range list {
			desc := ""
			if pr, err := rules.Parse(sr); err == nil {
				desc = pr.Describe(names)
			}
			out = append(out, ruleView{sr, desc})
		}
		return nil
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// saveRule creates (id "") or updates a rule.
func (s *Server) saveRule(r *http.Request, id string, rule *rules.Rule, createdBy string) (*store.Rule, error) {
	p := current(r)
	err := s.withMail(r, func(tx *store.Tx) error {
		if err := s.checkRule(tx, rule); err != nil {
			return err
		}
		rule.TenantID, rule.UserID = p.User.TenantID, p.User.ID
		if id == "" {
			rule.CreatedBy = createdBy
			return tx.CreateRule(&rule.Rule)
		}
		rule.ID = id
		if err := tx.UpdateRule(&rule.Rule); err != nil {
			return err
		}
		saved, err := tx.RuleByID(id)
		if err == nil {
			rule.Rule = *saved
		}
		return err
	})
	if isBadUUID(err) {
		return nil, notFound()
	}
	return &rule.Rule, err
}

func (s *Server) createRule(w http.ResponseWriter, r *http.Request) error {
	var req ruleRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	saved, err := s.saveRule(r, "", req.rule(), "user")
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, saved)
	return nil
}

func (s *Server) updateRule(w http.ResponseWriter, r *http.Request) error {
	var req ruleRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	saved, err := s.saveRule(r, r.PathValue("id"), req.rule(), "")
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, saved)
	return nil
}

func (s *Server) deleteRule(w http.ResponseWriter, r *http.Request) error {
	err := s.withMail(r, func(tx *store.Tx) error { return tx.DeleteRule(r.PathValue("id")) })
	if isBadUUID(err) {
		return notFound()
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type orderRequest struct {
	IDs []string `json:"ids"`
}

func (s *Server) orderRules(w http.ResponseWriter, r *http.Request) error {
	var req orderRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	if err := s.withMail(r, func(tx *store.Tx) error { return tx.OrderRules(current(r).User.ID, req.IDs) }); err != nil {
		if isBadUUID(err) {
			return badRequest("ids", "Invalid rule id.")
		}
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// ---- preview and running on existing mail ----

const previewScan = 5000 // newest messages a preview or run looks at

type example struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
	From    string `json:"from"`
	Date    string `json:"date"`
}

// rulePreview says what a rule would do to existing mail.
type rulePreview struct {
	Description string    `json:"description"`
	Matched     int       `json:"matched"`
	Scanned     int       `json:"scanned"`
	Examples    []example `json:"examples"`
	ids         []string
}

// previewRule matches a (valid) rule against the user's newest messages,
// limited to scope.
func (s *Server) previewRule(r *http.Request, rule *rules.Rule, scope *store.MailScope) (*rulePreview, error) {
	p := current(r)
	pv := &rulePreview{Examples: []example{}}
	err := s.withMail(r, func(tx *store.Tx) error {
		if err := s.checkRule(tx, rule); err != nil {
			return err
		}
		names, err := s.folderNames(tx, p.User.ID)
		if err != nil {
			return err
		}
		pv.Description = rule.Describe(names)
		msgs, err := tx.RuleMessages(p.User.ID, nil, previewScan)
		if err != nil {
			return err
		}
		pv.Scanned = len(msgs)
		for i := range msgs {
			m := &msgs[i]
			if !scope.Allows(m.AccountID, m.MailboxID) || !rule.Matches(m) {
				continue
			}
			pv.Matched++
			pv.ids = append(pv.ids, m.ID)
			if len(pv.Examples) < 5 {
				from := m.FromName
				if from == "" {
					from = m.FromAddress
				}
				pv.Examples = append(pv.Examples, example{m.ID, m.Subject, from, m.Date.Format("2006-01-02")})
			}
		}
		return nil
	})
	return pv, err
}

func (s *Server) previewRuleHandler(w http.ResponseWriter, r *http.Request) error {
	var req ruleRequest
	if err := decode(w, r, &req); err != nil {
		return err
	}
	pv, err := s.previewRule(r, req.rule(), nil)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, pv)
	return nil
}

// runRule applies a saved rule to the existing mail it matches.
func (s *Server) runRule(w http.ResponseWriter, r *http.Request) error {
	var sr *store.Rule
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		sr, err = tx.RuleByID(r.PathValue("id"))
		return err
	}); err != nil {
		if isBadUUID(err) {
			return notFound()
		}
		return err
	}
	rule, err := rules.Parse(*sr)
	if err != nil {
		return ruleProblem(err)
	}
	out, err := s.runOnExisting(r, rule, nil)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (s *Server) runOnExisting(r *http.Request, rule *rules.Rule, scope *store.MailScope) (*rules.Outcome, error) {
	pv, err := s.previewRule(r, rule, scope)
	if err != nil {
		return nil, err
	}
	who := actor(current(r))
	who.ByHand = false // the rule decides, not the user about each message
	out := &rules.Outcome{Matched: pv.Matched, Errors: []string{}}
	queued := false
	for _, id := range pv.ids {
		q, err := rules.Apply(r.Context(), s.store, who, rule, id)
		queued = queued || q
		var ae *actions.Error
		switch {
		case err == nil:
			out.Changed++
		case errors.As(err, &ae) || errors.Is(err, store.ErrNotFound):
			if len(out.Errors) < 5 {
				out.Errors = append(out.Errors, err.Error())
			}
		default:
			return nil, err
		}
	}
	if queued {
		s.sync.Kick()
	}
	return out, nil
}
