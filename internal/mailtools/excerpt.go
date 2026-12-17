package mailtools

import (
	"strings"
	"unicode"
)

// Limits on the excerpts of one message.
const (
	defaultContext  = 2 // lines before and after a match
	maxContext      = 5
	defaultExcerpts = 3 // excerpts per message
	maxExcerpts     = 10
	lineChars       = 240 // a longer line is cut to this much around the match
	excerptChars    = 1200
)

// Excerpts finds the lines of text that contain a word (a word stem, any
// case) and returns each match with context lines before and after it.
// Matches close to each other share one excerpt. At most max excerpts come
// back, and the number of matches left out.
func Excerpts(text string, words []string, context, max int) (found []string, more int) {
	lines := textLines(text)
	hits := matchingLines(lines, words)
	for i := 0; i < len(hits); {
		from, to := hits[i]-context, hits[i]+context
		j := i + 1
		for j < len(hits) && hits[j]-context <= to+1 {
			to = hits[j] + context
			j++
		}
		if len(found) == max {
			more++
		} else {
			found = append(found, window(lines, words, from, to))
		}
		i = j
	}
	return found, more
}

// textLines splits text into its lines, leaving out the empty ones: context
// is counted in lines with something in them.
func textLines(text string) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

func matchingLines(lines, words []string) []int {
	var hits []int
	for i, l := range lines {
		if indexAny([]rune(l), words) >= 0 {
			hits = append(hits, i)
		}
	}
	return hits
}

// window joins lines from..to (clipped to the text), each line shortened.
func window(lines, words []string, from, to int) string {
	if from < 0 {
		from = 0
	}
	if to >= len(lines) {
		to = len(lines) - 1
	}
	parts := make([]string, 0, to-from+1)
	for _, l := range lines[from : to+1] {
		parts = append(parts, around([]rune(l), words, lineChars))
	}
	out, _ := cut(strings.Join(parts, "\n"), excerptChars)
	return out
}

// around shortens a line to n runes, around the first word found in it.
func around(line []rune, words []string, n int) string {
	if len(line) <= n {
		return string(line)
	}
	start := indexAny(line, words) - n/2
	if start < 0 {
		start = 0
	}
	if start+n > len(line) {
		start = len(line) - n
	}
	s := string(line[start : start+n])
	if start > 0 {
		s = "…" + s
	}
	if start+n < len(line) {
		s += "…"
	}
	return s
}

// indexAny is where the first of the words starts in line, ignoring case,
// or -1.
func indexAny(line []rune, words []string) int {
	low := make([]rune, len(line))
	for i, r := range line {
		low[i] = unicode.ToLower(r)
	}
	best := -1
	for _, w := range words {
		if i := indexRunes(low, []rune(w)); i >= 0 && (best < 0 || i < best) {
			best = i
		}
	}
	return best
}

func indexRunes(hay, needle []rune) int {
	if len(needle) == 0 {
		return -1
	}
next:
	for i := 0; i+len(needle) <= len(hay); i++ {
		for j, r := range needle {
			if hay[i+j] != r {
				continue next
			}
		}
		return i
	}
	return -1
}
