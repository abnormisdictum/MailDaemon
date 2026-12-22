package api

import (
	"net/http"

	"github.com/abnormisdictum/maildaemon/internal/spamfilter"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Each user's own spam filter: its settings and what it learned. Spam rules
// are rules (handlers_rules.go); marking mail is an action (actions).

// spamView is the filter as its settings page shows it.
type spamView struct {
	store.SpamSettings
	Learned store.SpamLearned `json:"learned"`
	// AIAvailable: the AI model may be asked, if the user turns it on.
	AIAvailable bool `json:"ai_available"`
}

func (s *Server) spamView(r *http.Request) (*spamView, error) {
	p := current(r)
	v := &spamView{}
	if err := s.withMail(r, func(tx *store.Tx) (err error) {
		v.SpamSettings, v.Learned, err = tx.SpamSettings(p.User.ID, p.User.TenantID)
		return err
	}); err != nil {
		return nil, err
	}
	_, _, reason, err := s.aiAccess(r, "")
	if err != nil || reason != "" {
		return v, err
	}
	err = s.store.Tx(r.Context(), store.SystemScope(), func(tx *store.Tx) (err error) {
		v.AIAvailable, err = spamfilter.AIAllowed(tx, s.settings, p.User.TenantID)
		return err
	})
	return v, err
}

func (s *Server) getSpam(w http.ResponseWriter, r *http.Request) error {
	v, err := s.spamView(r)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, v)
	return nil
}

// saveSpam changes the settings; fields left out stay as they are.
func (s *Server) saveSpam(w http.ResponseWriter, r *http.Request) error {
	v, err := s.spamView(r)
	if err != nil {
		return err
	}
	set := v.SpamSettings
	if err := decode(w, r, &set); err != nil {
		return err
	}
	if set.Threshold < 50 || set.Threshold > 99 {
		return badRequest("threshold", "The spam score must be 50 to 99.")
	}
	switch set.Action {
	case store.SpamToJunk, store.SpamKeep, store.SpamDelete:
	default:
		return badRequest("action", "Choose what happens to spam: junk, keep or delete.")
	}
	p := current(r)
	if err := s.withMail(r, func(tx *store.Tx) error { return tx.SaveSpamSettings(p.User.ID, p.User.TenantID, set) }); err != nil {
		return err
	}
	v.SpamSettings = set
	writeJSON(w, http.StatusOK, v)
	return nil
}

// forgetSpam clears what the user's filter learned.
func (s *Server) forgetSpam(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	if err := s.withMail(r, func(tx *store.Tx) error { return tx.ForgetSpam(p.User.ID, p.User.TenantID) }); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
