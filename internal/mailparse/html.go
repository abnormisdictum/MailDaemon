package mailparse

import (
	"html"
	"regexp"
	"strings"
)

var (
	reDropBlocks = regexp.MustCompile(`(?is)<(script|style|head|title)\b.*?</(script|style|head|title)\s*>`)
	reComments   = regexp.MustCompile(`(?s)<!--.*?-->`)
	reBreaks     = regexp.MustCompile(`(?i)<\s*(br|/p|/div|/tr|/h[1-6]|/li|/blockquote|/table)\b[^>]*>`)
	reListItem   = regexp.MustCompile(`(?i)<\s*li\b[^>]*>`)
	reTags       = regexp.MustCompile(`(?s)<[^>]*>`)
	reBlankLines = regexp.MustCompile(`\n[ \t]*\n(?:[ \t]*\n)+`)
	reSpaces     = regexp.MustCompile(`[ \t\x{00A0}]+`)
)

// htmlToText produces readable plain text from an HTML body. It is used only
// for display and search; the HTML itself is kept in its part.
func htmlToText(s string) string {
	s = reDropBlocks.ReplaceAllString(s, "")
	s = reComments.ReplaceAllString(s, "")
	s = reListItem.ReplaceAllString(s, "\n• ")
	s = reBreaks.ReplaceAllString(s, "\n")
	s = reTags.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(reSpaces.ReplaceAllString(l, " "))
	}
	s = strings.Join(lines, "\n")
	s = reBlankLines.ReplaceAllString(s, "\n\n")
	return clean(strings.TrimSpace(s))
}
