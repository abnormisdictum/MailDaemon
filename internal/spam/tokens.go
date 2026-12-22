// Package spam decides whether a message is spam. It adds up three kinds of
// evidence: signs any spam shows (signs.go), what the user's own filter
// learned from their decisions (bayes.go), and who the sender is to the
// user. It works without AI; an AI model can add an opinion (filter.go in
// spamfilter).
package spam

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/abnormisdictum/maildaemon/internal/store"
)

const (
	maxTokens = 400 // per message: enough to know it, and bounded
	maxWord   = 25  // runes; longer "words" are codes and addresses
)

var (
	wordRe = regexp.MustCompile(`[\p{L}\p{N}$€£][\p{L}\p{N}'’$€£%-]{2,}`)
	urlRe  = regexp.MustCompile(`(?i)https?://([^/\s"'<>?#]+)`)
	letter = regexp.MustCompile(`\p{L}`)
)

// Tokens are the features of a message the filter learns from: its sender,
// the sites it links to, the kinds of its attachments and its words.
func Tokens(m *store.SpamMessage) []string {
	seen := map[string]bool{}
	out := []string{}
	add := func(kind, v string) {
		t := kind + ":" + v
		if v != "" && !seen[t] && len(out) < maxTokens {
			seen[t] = true
			out = append(out, t)
		}
	}
	add("from", strings.ToLower(m.FromAddress))
	add("site", baseDomain(domainOf(m.FromAddress)))
	for _, h := range linkHosts(m) {
		add("link", baseDomain(h))
	}
	for _, f := range m.Files {
		add("file", extension(f))
	}
	for _, w := range words(m.FromName) {
		add("name", w)
	}
	for _, w := range words(m.Subject) {
		add("subject", w)
	}
	for _, w := range words(m.Text) {
		add("word", w)
	}
	return out
}

// words are the lower-case words of a text; numbers alone say nothing.
func words(text string) []string {
	var out []string
	for _, w := range wordRe.FindAllString(strings.ToLower(text), -1) {
		if utf8.RuneCountInString(w) <= maxWord && letter.MatchString(w) {
			out = append(out, w)
		}
	}
	return out
}

// linkHosts are the hosts a message links to, in its text and its HTML.
func linkHosts(m *store.SpamMessage) []string {
	var out []string
	for _, text := range []string{m.Text, m.HTML} {
		for _, x := range urlRe.FindAllStringSubmatch(text, 200) {
			out = append(out, hostOnly(x[1]))
		}
	}
	return out
}

// hostOnly drops a user name and a port from the host part of an address.
func hostOnly(s string) string {
	s = strings.ToLower(s[strings.LastIndex(s, "@")+1:])
	if i := strings.IndexByte(s, ':'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSuffix(s, ".")
}

func domainOf(address string) string {
	i := strings.LastIndex(address, "@")
	if i < 0 {
		return ""
	}
	return strings.ToLower(address[i+1:])
}

// baseDomain is the part of a host name its owner registered: the last two
// labels, or three under endings such as co.uk.
func baseDomain(host string) string {
	l := strings.Split(host, ".")
	n := 2
	if len(l) > 2 && len(l[len(l)-1]) == 2 && len(l[len(l)-2]) <= 3 {
		n = 3
	}
	if len(l) <= n {
		return host
	}
	return strings.Join(l[len(l)-n:], ".")
}

func extension(file string) string {
	i := strings.LastIndexByte(file, '.')
	if i < 0 || len(file)-i > 8 {
		return ""
	}
	return strings.ToLower(file[i+1:])
}
