// Package spamfilter runs the spam filter on new mail and lets it learn in
// the background. The judging itself is in the spam package.
package spamfilter

import (
	"context"
	"log/slog"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/actions"
	"github.com/abnormisdictum/maildaemon/internal/activity"
	"github.com/abnormisdictum/maildaemon/internal/rules"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/spam"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// Filter judges new mail.
type Filter struct {
	Store    *store.Store
	Settings *settings.Service
	Log      *slog.Logger
	Kick     func() // wakes the sync worker after server changes were queued
	Activity *activity.Board
	// LearnAfter is how long mail must lie in a folder before it teaches the
	// filter, so there is time to correct a mistake.
	LearnAfter time.Duration

	ai chan struct{} // limits questions to the AI server
}

// New creates a filter.
func New(log *slog.Logger, st *store.Store, set *settings.Service, kick func()) *Filter {
	return &Filter{Store: st, Settings: set, Log: log, Kick: kick, LearnAfter: 48 * time.Hour, ai: make(chan struct{}, 2)}
}

// unsureFrom is the score from which mail looks odd enough to ask the AI
// about it, if the user wants that. Mail from people they know stays below.
const unsureFrom = 10

// user is what the filter needs to know about whose mail it judges.
type user struct {
	actions.Actor
	set     store.SpamSettings
	learned store.SpamLearned
	rules   []*rules.Rule
	msgs    map[string]*store.RuleMessage // for the rules
	judge   map[string]bool               // the messages to judge
	scope   store.MailScope               // the mail AI may read
}

// Process judges newly downloaded messages, deals with the spam, and hands
// the rest on: to rules, notifications and open pages. Mail waits for
// nothing but the database, except the messages the AI model is asked about:
// those are handed on separately when it answered or took too long.
func (f *Filter) Process(ctx context.Context, who actions.Actor, ids []string, next func(ctx context.Context, ids []string)) {
	u, err := f.load(ctx, who, ids)
	if err != nil {
		f.Log.Error("the spam filter could not load its settings", "user", who.UserID, "err", err)
		next(ctx, ids)
		return
	}
	var good, unsure []string
	verdicts := map[string]spam.Verdict{}
	askAI := u.set.Enabled && u.set.UseAI && f.aiAllowed(ctx, who.TenantID)
	queued := false
	for _, id := range ids {
		if !u.judge[id] {
			good = append(good, id)
			continue
		}
		v, isSpam, q, err := f.decide(ctx, u, id)
		queued = queued || q
		switch m := u.msgs[id]; {
		case err != nil:
			f.Log.Warn("the spam filter could not judge a message", "message", id, "err", err)
			good = append(good, id)
		case isSpam:
		case askAI && v.Score >= unsureFrom && m != nil && u.scope.Allows(m.AccountID, m.MailboxID):
			unsure = append(unsure, id)
			verdicts[id] = v
		default:
			good = append(good, id)
		}
	}
	f.kick(queued)
	next(ctx, good)
	if len(unsure) > 0 {
		go func() {
			ctx := context.WithoutCancel(ctx)
			next(ctx, f.askAbout(ctx, u, unsure, verdicts))
		}()
	}
}

func (f *Filter) kick(queued bool) {
	if queued && f.Kick != nil {
		f.Kick()
	}
}

func (f *Filter) load(ctx context.Context, who actions.Actor, ids []string) (*user, error) {
	u := &user{Actor: who, msgs: map[string]*store.RuleMessage{}}
	err := f.Store.Tx(ctx, store.UserScope(who.TenantID, who.UserID), func(tx *store.Tx) (err error) {
		if u.judge, err = tx.NewMailToFilter(who.UserID, ids); err != nil || len(u.judge) == 0 {
			return err
		}
		if u.set, u.learned, err = tx.SpamSettings(who.UserID, who.TenantID); err != nil {
			return err
		}
		prefs, err := tx.UserPrefs(who.UserID, who.TenantID)
		if err != nil {
			return err
		}
		u.scope = prefs.AIScope
		if u.rules, err = spamRules(tx, who.UserID); err != nil {
			return err
		}
		list, err := tx.RuleMessages(who.UserID, ids, len(ids))
		for i := range list {
			u.msgs[list[i].ID] = &list[i]
		}
		return err
	})
	return u, err
}

func spamRules(tx *store.Tx, userID string) ([]*rules.Rule, error) {
	list, err := tx.ListRules(userID)
	if err != nil {
		return nil, err
	}
	var out []*rules.Rule
	for _, sr := range list {
		if r, err := rules.Parse(sr); err == nil && r.Enabled && r.Spam() {
			out = append(out, r)
		}
	}
	return out, nil
}

// decide judges one message: the user's own spam rules have the last word,
// also while the filter is off; the first that matches counts.
func (f *Filter) decide(ctx context.Context, u *user, id string) (v spam.Verdict, isSpam, queued bool, err error) {
	err = f.Store.Tx(ctx, store.UserScope(u.TenantID, u.UserID), func(tx *store.Tx) error {
		if m := u.msgs[id]; m != nil {
			for _, r := range u.rules {
				if !r.Matches(m) {
					continue
				}
				if isSpam = r.IsSpam(); !isSpam {
					return tx.SetSpam(id, false, "rule")
				}
				if err := tx.SetSpamScore(id, 100, []string{"your rule “" + r.Name + "” says so"}); err != nil {
					return err
				}
				queued, err = actions.MarkSpam(tx, u.Actor, id, "rule")
				return err
			}
		}
		if !u.set.Enabled {
			return nil
		}
		m, err := tx.SpamMessage(id)
		if err != nil {
			return err
		}
		if v, err = spam.Judge(tx, u.UserID, u.TenantID, m, u.set, u.learned); err != nil {
			return err
		}
		isSpam, queued, err = settle(tx, u, id, v)
		return err
	})
	return v, isSpam, queued, err
}

// settle records a verdict and, if it says spam, deals with the message.
func settle(tx *store.Tx, u *user, id string, v spam.Verdict) (isSpam, queued bool, err error) {
	if err := tx.SetSpamScore(id, v.Score, v.Reasons); err != nil {
		return false, false, err
	}
	if v.Score < u.set.Threshold {
		return false, false, nil
	}
	queued, err = actions.MarkSpam(tx, u.Actor, id, "filter")
	return true, queued, err
}
