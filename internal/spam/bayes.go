package spam

import (
	"math"
	"sort"

	"github.com/abnormisdictum/maildaemon/internal/store"
)

const (
	minLearned = 10  // messages of each kind before words count: fewer make common words look like spam
	maxClues   = 150 // the most telling tokens decide
)

// bayes is the chance (0 to 1) that a message with these tokens is spam,
// from the messages the user's filter learned. ok is false while it learned
// too little to say. It combines the tokens as Gary Robinson and SpamBayes
// do: the evidence for spam and for good mail is weighed separately, so a
// message with much of both comes out undecided, not extreme.
func bayes(tokens []string, counts map[string]store.TokenCount, n store.SpamLearned) (p float64, ok bool) {
	if n.Spam < minLearned || n.Good < minLearned {
		return 0.5, false
	}
	var clues []float64
	for _, t := range tokens {
		if c := counts[t]; c.Spam+c.Good > 0 {
			if q := tokenChance(c, n); math.Abs(q-0.5) >= 0.1 {
				clues = append(clues, q)
			}
		}
	}
	if len(clues) == 0 {
		return 0.5, true
	}
	sort.Slice(clues, func(i, j int) bool { return math.Abs(clues[i]-0.5) > math.Abs(clues[j]-0.5) })
	clues = clues[:min(len(clues), maxClues)]
	var spam, good float64
	for _, q := range clues {
		spam += math.Log(1 - q)
		good += math.Log(q)
	}
	s := 1 - chi2(-2*spam, 2*len(clues))
	g := 1 - chi2(-2*good, 2*len(clues))
	return (1 + s - g) / 2, true
}

// tokenChance is how spammy one token is. A token seen in few messages
// stays near one half.
func tokenChance(c store.TokenCount, n store.SpamLearned) float64 {
	const strength, unknown = 0.45, 0.5
	spam := math.Min(1, float64(c.Spam)/float64(n.Spam))
	good := math.Min(1, float64(c.Good)/float64(n.Good))
	seen := float64(c.Spam + c.Good)
	return (strength*unknown + seen*spam/(spam+good)) / (strength + seen)
}

// chi2 is the chance that a chi-squared value with v (even) degrees of
// freedom is at least x.
func chi2(x float64, v int) float64 {
	m := x / 2
	term := math.Exp(-m)
	sum := term
	for i := 1; i < v/2; i++ {
		term *= m / float64(i)
		sum += term
	}
	return math.Min(sum, 1)
}
