package spamfilter

import (
	"context"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/spam"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

const (
	learnEvery = time.Hour
	learnBatch = 200 // messages of each kind, per user and round
	pruneEvery = 24  // rounds
)

// Run lets every user's filter learn from their folders until ctx ends.
func (f *Filter) Run(ctx context.Context) {
	wait := time.NewTimer(time.Minute) // let the first syncs go first
	defer wait.Stop()
	for round := 0; ; round++ {
		select {
		case <-ctx.Done():
			return
		case <-wait.C:
		}
		f.LearnRound(ctx)
		if round%pruneEvery == 0 {
			if err := f.Store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error { return tx.PruneSpamTokens() }); err != nil {
				f.Log.Warn("the spam filter could not tidy up", "err", err)
			}
		}
		wait.Reset(learnEvery)
	}
}

// LearnRound teaches each user's filter from mail in their Junk folders and
// from mail they read and kept, for users who did not turn that off.
func (f *Filter) LearnRound(ctx context.Context) {
	var users []struct{ UserID, TenantID string }
	if err := f.Store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) { users, err = tx.MailUsers(); return err }); err != nil {
		f.Log.Error("the spam filter could not list users", "err", err)
		return
	}
	for _, u := range users {
		for _, isSpam := range []bool{true, false} {
			if err := f.learnFolders(ctx, u.TenantID, u.UserID, isSpam); err != nil && ctx.Err() == nil {
				f.Log.Warn("the spam filter could not learn", "user", u.UserID, "err", err)
			}
		}
	}
}

func (f *Filter) learnFolders(ctx context.Context, tenantID, userID string, isSpam bool) error {
	scope := store.UserScope(tenantID, userID)
	var ids []string
	if err := f.Store.Tx(ctx, scope, func(tx *store.Tx) error {
		set, n, err := tx.SpamSettings(userID, tenantID)
		if err != nil || !set.Enabled || !set.LearnFolders || !wantsMore(n, isSpam) {
			return err
		}
		ids, err = tx.SpamToLearn(userID, isSpam, time.Now().Add(-f.LearnAfter), learnBatch)
		return err
	}); err != nil {
		return err
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := f.Store.Tx(ctx, scope, func(tx *store.Tx) error {
			m, err := tx.SpamMessage(id)
			if err != nil {
				return err
			}
			return spam.Learn(tx, userID, tenantID, m, isSpam)
		})
		if err != nil && err != store.ErrNotFound {
			return err
		}
	}
	return nil
}

// wantsMore keeps the two kinds in balance: a filter that knows thousands
// of good messages and three spam learns nothing from more good ones.
func wantsMore(n store.SpamLearned, isSpam bool) bool {
	if isSpam {
		return n.Spam < 3*n.Good+200
	}
	return n.Good < 3*n.Spam+200
}
