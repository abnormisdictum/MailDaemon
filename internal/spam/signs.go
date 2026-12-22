package spam

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/abnormisdictum/maildaemon/internal/store"
)

// A Sign is a trait of spam that needs no learning. Weight is in log-odds:
// 1 makes spam about 2.7 times as likely. A sender writes most of a message
// and can forge any header, so a sign only ever counts against a message; a
// header that claims a message is clean counts for nothing.
type Sign struct {
	Weight float64
	Text   string // for the user, after "because"
}

// signs lists every sign a message shows.
func signs(m *store.SpamMessage) []Sign {
	var out []Sign
	for _, check := range []func(*store.SpamMessage) Sign{
		providerSaysSpam, failedAuthentication, nameHidesAddress, otherReplyAddress, mixedAlphabets, hiddenCharacters,
		shouting, linkLies, linkToNumber, lookalikeLink, dangerousFile, missingHeaders, onlyAnImage, notAddressedToUser,
	} {
		if s := check(m); s.Weight > 0 {
			out = append(out, s)
		}
	}
	return out
}

// header is the first header field of that name: the last server to handle
// a message, the user's own, adds its fields at the top.
func header(m *store.SpamMessage, name string) string {
	for _, h := range m.Headers {
		if strings.EqualFold(h.Name, name) {
			return strings.ToLower(h.Value)
		}
	}
	return ""
}

var sclRe = regexp.MustCompile(`\bscl:\s*(\d)`)

func providerSaysSpam(m *store.SpamMessage) Sign {
	scl := strings.TrimSpace(header(m, "X-MS-Exchange-Organization-SCL"))
	if x := sclRe.FindStringSubmatch(header(m, "X-Forefront-Antispam-Report")); x != nil {
		scl = x[1]
	}
	level, _ := strconv.Atoi(scl)
	if strings.HasPrefix(header(m, "X-Spam-Flag"), "yes") || strings.HasPrefix(header(m, "X-Spam-Status"), "yes") || level >= 5 {
		return Sign{5, "the mail provider marked it as spam"}
	}
	return Sign{}
}

// failedAuthentication: only the most telling failure counts, since
// forwarding breaks several checks of an honest message at once.
func failedAuthentication(m *store.SpamMessage) Sign {
	r := header(m, "Authentication-Results")
	switch {
	case strings.Contains(r, "dmarc=fail"):
		return Sign{2, "the sender's address failed the check against forgery (DMARC)"}
	case strings.Contains(r, "spf=fail"), strings.Contains(r, "spf=softfail"):
		return Sign{1, "it came from a server the sender's domain does not list (SPF)"}
	case strings.Contains(r, "dkim=fail"):
		return Sign{0.7, "its signature is not valid (DKIM)"}
	}
	return Sign{}
}

var addressRe = regexp.MustCompile(`[\p{L}\p{N}._%+-]+@[\p{L}\p{N}.-]+\.\p{L}{2,}`)

func nameHidesAddress(m *store.SpamMessage) Sign {
	shown := addressRe.FindString(m.FromName)
	if shown != "" && baseDomain(domainOf(shown)) != baseDomain(domainOf(m.FromAddress)) {
		return Sign{2.5, "the sender's name shows another address than the real one"}
	}
	return Sign{}
}

func otherReplyAddress(m *store.SpamMessage) Sign {
	to := addressRe.FindString(header(m, "Reply-To"))
	if to != "" && baseDomain(domainOf(to)) != baseDomain(domainOf(m.FromAddress)) {
		return Sign{0.8, "replies go to another domain than the sender's"}
	}
	return Sign{}
}

// mixedAlphabets finds words that mix Latin with Cyrillic or Greek letters,
// which look the same: a way around filters and a mask for false names.
func mixedAlphabets(m *store.SpamMessage) Sign {
	for _, w := range strings.Fields(m.FromName + " " + m.Subject) {
		latin := strings.IndexFunc(w, func(r rune) bool { return unicode.Is(unicode.Latin, r) }) >= 0
		other := strings.IndexFunc(w, func(r rune) bool { return unicode.In(r, unicode.Cyrillic, unicode.Greek) }) >= 0
		if latin && other {
			return Sign{2.5, "it mixes letters of different alphabets that look the same"}
		}
	}
	return Sign{}
}

func hiddenCharacters(m *store.SpamMessage) Sign {
	if strings.ContainsAny(m.Subject+m.FromName, "\u200b\u2060\u00ad\u202e") {
		return Sign{1.5, "there are invisible characters in the subject or the sender's name"}
	}
	return Sign{}
}

func shouting(m *store.SpamMessage) Sign {
	letters, upper := 0, 0
	for _, r := range m.Subject {
		if unicode.IsLetter(r) {
			letters++
			if unicode.IsUpper(r) {
				upper++
			}
		}
	}
	if letters >= 10 && upper*10 >= letters*8 || strings.Contains(m.Subject, "!!") || strings.Contains(m.Subject, "$$") {
		return Sign{0.8, "the subject shouts"}
	}
	return Sign{}
}

var (
	anchorRe = regexp.MustCompile(`(?is)<a\s[^>]*?href\s*=\s*["']?https?://([^/"'\s>?#]+)[^>]*>(.*?)</a>`)
	tagRe    = regexp.MustCompile(`(?s)<[^>]*>`)
	shownRe  = regexp.MustCompile(`(?i)^\s*(?:https?://)?((?:[a-z0-9-]+\.)+[a-z]{2,})(?:[/?#]\S*)?\s*$`)
	numberRe = regexp.MustCompile(`^\d+(\.\d+){3}$|^0x|^\d+$|^\[`)
)

// linkLies: a link whose text is one site's address but that goes to
// another. Newsletters that count clicks do it too, so it weighs little.
func linkLies(m *store.SpamMessage) Sign {
	for _, a := range anchorRe.FindAllStringSubmatch(m.HTML, 200) {
		shown := shownRe.FindStringSubmatch(tagRe.ReplaceAllString(a[2], ""))
		if shown != nil && baseDomain(strings.ToLower(shown[1])) != baseDomain(hostOnly(a[1])) {
			return Sign{1.2, "a link shows another address than the one it opens"}
		}
	}
	return Sign{}
}

func linkToNumber(m *store.SpamMessage) Sign {
	for _, h := range linkHosts(m) {
		if numberRe.MatchString(h) {
			return Sign{2, "a link goes to a bare number instead of a named site"}
		}
	}
	return Sign{}
}

func lookalikeLink(m *store.SpamMessage) Sign {
	for _, h := range append(linkHosts(m), domainOf(m.FromAddress)) {
		if strings.HasPrefix(h, "xn--") || strings.Contains(h, ".xn--") {
			return Sign{1.2, "an address uses special letters that can imitate another site"}
		}
	}
	return Sign{}
}

var dangerous = map[string]bool{"exe": true, "scr": true, "js": true, "jse": true, "vbs": true, "vbe": true, "wsf": true, "bat": true,
	"cmd": true, "com": true, "pif": true, "msi": true, "ps1": true, "lnk": true, "hta": true, "iso": true, "img": true, "jar": true}

func dangerousFile(m *store.SpamMessage) Sign {
	for _, f := range m.Files {
		switch ext := extension(f); {
		case dangerous[ext]:
			return Sign{3, "it carries a program (" + ext + " file)"}
		case ext == "html" || ext == "htm":
			return Sign{1.5, "it carries a web page as an attachment"}
		}
	}
	return Sign{}
}

func missingHeaders(m *store.SpamMessage) Sign {
	if m.MessageID == "" || !m.HasDate || m.FromAddress == "" {
		return Sign{1, "it lacks the sender, date or number every mail program adds"}
	}
	return Sign{}
}

func onlyAnImage(m *store.SpamMessage) Sign {
	if len(strings.TrimSpace(m.Text)) < 40 && strings.Contains(strings.ToLower(m.HTML), "<img") {
		return Sign{0.8, "it is only an image, with hardly any text"}
	}
	return Sign{}
}

func notAddressedToUser(m *store.SpamMessage) Sign {
	for _, r := range m.Recipients {
		if strings.EqualFold(r, m.AccountEmail) {
			return Sign{}
		}
	}
	return Sign{0.4, "it is not addressed to you"}
}
