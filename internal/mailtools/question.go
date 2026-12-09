package mailtools

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Reading filters out of a question in English or Swedish, so that "how many
// invoices from Telia did I get in November?" searches November's mail from
// Telia for "invoice" instead of the words "november" and "telia" anywhere.

var months = map[string]time.Month{
	"january": 1, "jan": 1, "januari": 1, "february": 2, "feb": 2, "februari": 2, "march": 3, "mar": 3, "mars": 3,
	"april": 4, "apr": 4, "may": 5, "maj": 5, "june": 6, "jun": 6, "juni": 6, "july": 7, "jul": 7, "juli": 7,
	"august": 8, "aug": 8, "augusti": 8, "september": 9, "sep": 9, "sept": 9, "october": 10, "oct": 10, "oktober": 10, "okt": 10,
	"november": 11, "nov": 11, "december": 12, "dec": 12,
}

var (
	reISODate   = regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)
	reLastN     = regexp.MustCompile(`\b(?:last|past|the last|the past|senaste|de senaste|sista)\s+(\d{1,3})\s+(days?|weeks?|months?|dagar(?:na)?|veckor(?:na)?|månader(?:na)?)\b`)
	reMonthYear = regexp.MustCompile(`\b(?:in |i |during |under )?(january|januari|february|februari|march|mars|april|may|maj|june|juni|july|juli|august|augusti|september|october|oktober|november|december|jan|feb|mar|apr|jun|jul|aug|sept?|oct|okt|nov|dec)(?:\s+(\d{4}))?\b`)
	reYear      = regexp.MustCompile(`\b(?:in |i |during |under |year |året )?((?:19|20)\d{2})\b(\s*(?:(?:kr|sek|eur|usd|nok|dkk|kronor|euro|dollars?|st|pcs)\b|%|:-))?`)
	reFrom      = regexp.MustCompile(`\b(?:from|från|sent by|skickade? av)\s+([\p{L}\p{N}._%+\-]+(?:@[\p{L}\p{N}.\-]+)?)`)
	reTo        = regexp.MustCompile(`\b(?:sent to|send to|skickade? till|skicka till|addressed to)\s+([\p{L}\p{N}._%+\-]+(?:@[\p{L}\p{N}.\-]+)?)`)
	rePunct     = regexp.MustCompile(`([?!,;:()"])`)
	reBroad     = regexp.MustCompile(`\b(how many|how much|hur många|hur mycket|number of|antal|count|räkna|list|lista|all|alla|allt|every|varje|summar\w*|sammanfatta\w*|sammanfattning|overview|översikt|most|flest|mest|which|vilka|statistics|statistik)\b`)
)

// fixed phrases, with the period they mean
var periods = []struct {
	words []string
	span  func(today time.Time) (time.Time, time.Time)
}{
	{[]string{"today", "idag", "i dag"}, func(t time.Time) (time.Time, time.Time) { return t, t.AddDate(0, 0, 1) }},
	{[]string{"yesterday", "igår", "i går"}, func(t time.Time) (time.Time, time.Time) { return t.AddDate(0, 0, -1), t }},
	{[]string{"this week", "denna vecka", "den här veckan", "i veckan"}, func(t time.Time) (time.Time, time.Time) {
		m := monday(t)
		return m, m.AddDate(0, 0, 7)
	}},
	{[]string{"last week", "förra veckan"}, func(t time.Time) (time.Time, time.Time) {
		m := monday(t)
		return m.AddDate(0, 0, -7), m
	}},
	{[]string{"this month", "denna månad", "den här månaden", "i månaden"}, func(t time.Time) (time.Time, time.Time) {
		m := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, t.Location())
		return m, m.AddDate(0, 1, 0)
	}},
	{[]string{"last month", "förra månaden"}, func(t time.Time) (time.Time, time.Time) {
		m := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, t.Location())
		return m.AddDate(0, -1, 0), m
	}},
	{[]string{"this year", "i år", "detta år", "det här året"}, func(t time.Time) (time.Time, time.Time) {
		y := time.Date(t.Year(), 1, 1, 0, 0, 0, 0, t.Location())
		return y, y.AddDate(1, 0, 0)
	}},
	{[]string{"last year", "förra året", "i fjol"}, func(t time.Time) (time.Time, time.Time) {
		y := time.Date(t.Year(), 1, 1, 0, 0, 0, 0, t.Location())
		return y.AddDate(-1, 0, 0), y
	}},
}

func monday(t time.Time) time.Time {
	d := (int(t.Weekday()) + 6) % 7
	return t.AddDate(0, 0, -d)
}

// words that follow "from" without naming a sender
var notSender = map[string]bool{"last": true, "the": true, "my": true, "this": true, "förra": true, "den": true, "min": true,
	"mina": true, "i": true, "a": true, "an": true, "all": true, "alla": true, "today": true, "idag": true, "yesterday": true, "igår": true}

// Question is what was read out of a question.
type Question struct {
	Filter Filter // dates and sender or recipient found in it
	Rest   string // the question without them, for keyword search
	Broad  bool   // it asks about many messages: counting, listing, summarizing
}

// HasFilter reports whether a date range, sender or recipient was found.
func (q Question) HasFilter() bool {
	f := q.Filter
	return f.After != "" || f.Before != "" || f.From != "" || f.To != ""
}

// ParseQuestion reads dates, a sender and a recipient out of a question.
// now is in the user's time zone.
func ParseQuestion(text string, now time.Time) Question {
	s := " " + rePunct.ReplaceAllString(strings.ToLower(text), " $1 ") + " "
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var q Question
	setSpan := func(a, b time.Time) {
		if q.Filter.After == "" {
			q.Filter.After, q.Filter.Before = a.Format("2006-01-02"), b.Format("2006-01-02")
		}
	}
	remove := func(loc []int) { s = s[:loc[0]] + " " + s[loc[1]:] }

	if m := reISODate.FindStringSubmatchIndex(s); m != nil {
		if d, err := time.ParseInLocation("2006-01-02", s[m[0]:m[1]], now.Location()); err == nil {
			setSpan(d, d.AddDate(0, 0, 1))
			remove(m[:2])
		}
	}
	if m := reLastN.FindStringSubmatchIndex(s); m != nil {
		n, _ := strconv.Atoi(s[m[2]:m[3]])
		unit := s[m[4]:m[5]]
		if n > 0 {
			var from time.Time
			switch {
			case strings.HasPrefix(unit, "day") || strings.HasPrefix(unit, "dag"):
				from = today.AddDate(0, 0, -n+1)
			case strings.HasPrefix(unit, "week") || strings.HasPrefix(unit, "veck"):
				from = today.AddDate(0, 0, -7*n+1)
			default:
				from = today.AddDate(0, -n, 1)
			}
			setSpan(from, today.AddDate(0, 0, 1))
		}
		remove(m[:2])
	}
	for _, p := range periods {
		for _, w := range p.words {
			if i := strings.Index(s, " "+w+" "); i >= 0 {
				a, b := p.span(today)
				setSpan(a, b)
				remove([]int{i, i + len(w) + 2})
			}
		}
	}
	// A month, maybe with a year: the most recent such month if no year.
	if m := reMonthYear.FindStringSubmatchIndex(s); m != nil && q.Filter.After == "" {
		name := s[m[2]:m[3]]
		// "may", "mar" and "jan" are also ordinary words: only "in may", "may 2025" and the like count.
		ambiguous := name == "may" || name == "mar" || name == "jan"
		hasPrefix := m[0] != m[2]
		if !ambiguous || hasPrefix || m[4] >= 0 {
			month := months[name]
			year := today.Year()
			if m[4] >= 0 {
				year, _ = strconv.Atoi(s[m[4]:m[5]])
			} else if month > today.Month() {
				year--
			}
			a := time.Date(year, month, 1, 0, 0, 0, 0, now.Location())
			setSpan(a, a.AddDate(0, 1, 0))
			remove(m[:2])
		}
	}
	if m := reYear.FindStringSubmatchIndex(s); m != nil && q.Filter.After == "" {
		y, _ := strconv.Atoi(s[m[2]:m[3]])
		if m[4] < 0 && y >= 1990 && y <= today.Year()+1 { // not an amount such as "2000 kr"
			a := time.Date(y, 1, 1, 0, 0, 0, 0, now.Location())
			setSpan(a, a.AddDate(1, 0, 0))
			remove(m[:2])
		}
	}
	if m := reTo.FindStringSubmatchIndex(s); m != nil && !notSender[s[m[2]:m[3]]] {
		q.Filter.To = strings.Trim(s[m[2]:m[3]], ".-")
		remove(m[:2])
	}
	if m := reFrom.FindStringSubmatchIndex(s); m != nil && !notSender[s[m[2]:m[3]]] {
		q.Filter.From = strings.Trim(s[m[2]:m[3]], ".-")
		remove(m[:2])
	}
	q.Broad = reBroad.MatchString(s) || q.HasFilter()
	q.Rest = strings.Join(strings.Fields(s), " ")
	return q
}

// Stem shortens a search word to a prefix that also matches its other
// forms: "invoices" → "invoice", "fakturor" → "faktur". Words are matched as
// prefixes, so a shorter stem only finds more.
func Stem(w string) string {
	r := []rune(w)
	for _, suf := range []string{"orna", "arna", "erna", "ies", "es", "or", "ar", "er", "s"} {
		sr := []rune(suf)
		if len(r)-len(sr) >= 4 && strings.HasSuffix(w, suf) {
			if suf == "ies" {
				return string(r[:len(r)-3])
			}
			return string(r[:len(r)-len(sr)])
		}
	}
	return w
}
