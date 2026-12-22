package spam

import (
	"fmt"
	"math"
	"strings"

	"github.com/abnormisdictum/maildaemon/internal/store"
)

// The evidence is added up in log-odds, starting from how rare spam is
// among mail that reached the inbox, and turned into a score of 0 to 100.
const (
	start         = -2.0 // about 12 in 100
	knownWeight   = -4.0 // the user wrote to the sender
	badSender     = 4.5  // the sender sent spam before, and nothing else
	goodSender    = -2.5
	maxWordWeight = 6.0
	aiSpam        = 4.5
	aiGood        = -2.0
)

// Verdict is what the filter thinks of a message.
type Verdict struct {
	Score   int      // 0 to 100
	Reasons []string // what speaks for spam, for the user
	sum     float64
}

func (v *Verdict) add(weight float64, reason string) {
	v.sum += weight
	if weight > 0 && reason != "" {
		v.Reasons = append(v.Reasons, reason)
	}
	v.Score = int(math.Round(100 / (1 + math.Exp(-v.sum))))
}

// AddAI adds an AI model's opinion. It weighs enough to tip a message that
// looks a little like spam, not to overrule strong evidence.
func (v *Verdict) AddAI(isSpam bool) {
	if isSpam {
		v.add(aiSpam, "the AI model takes it for spam")
	} else {
		v.add(aiGood, "")
	}
}

// Judge scores a message with a user's settings and what their filter learned.
func Judge(tx *store.Tx, userID, tenantID string, m *store.SpamMessage, set store.SpamSettings, learned store.SpamLearned) (Verdict, error) {
	v := Verdict{Reasons: []string{}}
	v.add(start, "")
	for _, s := range signs(m) {
		v.add(s.Weight, s.Text)
	}
	forged := failedAuthentication(m).Weight > 0

	tokens := Tokens(m)
	counts, err := tx.SpamTokens(userID, tenantID, tokens)
	if err != nil {
		return v, err
	}
	switch c := counts["from:"+strings.ToLower(m.FromAddress)]; {
	case c.Spam > 0 && c.Good == 0:
		v.add(badSender, "this sender sent you spam before")
	case c.Good > 0 && c.Spam == 0 && !forged:
		v.add(goodSender, "")
	}
	if p, ok := bayes(tokens, counts, learned); ok {
		p = math.Min(0.9999, math.Max(0.0001, p))
		w := math.Log(p / (1 - p))
		reason := ""
		if p >= 0.7 {
			reason = fmt.Sprintf("its words are like those of your other spam (%d%%)", int(p*100))
		}
		v.add(math.Min(maxWordWeight, math.Max(-maxWordWeight, w)), reason)
	}
	// Anyone can write a known name on a message, so a failed check cancels the trust.
	if set.TrustKnown && !forged && m.FromAddress != "" {
		known, err := tx.WroteTo(userID, m.FromAddress)
		if err != nil {
			return v, err
		}
		if known {
			v.add(knownWeight, "")
		}
	}
	return v, nil
}

// Learn teaches a user's filter that a message is spam or good mail. A
// message teaches once; a changed mind takes the first lesson back.
func Learn(tx *store.Tx, userID, tenantID string, m *store.SpamMessage, isSpam bool) error {
	label := -1
	if isSpam {
		label = 1
	}
	if m.Learned == label {
		return nil
	}
	count := func(l int) int {
		switch l {
		case label:
			return 1
		case m.Learned:
			return -1
		}
		return 0
	}
	if err := tx.AddSpamTokens(userID, tenantID, Tokens(m), count(1), count(-1)); err != nil {
		return err
	}
	m.Learned = label
	return tx.SetSpamLearned(m.ID, label)
}
