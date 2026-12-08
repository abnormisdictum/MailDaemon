package safehtml

import (
	"strings"
)

// sanitizeCSS rewrites a style sheet (inline is false) or a style attribute
// (inline is true):
//   - comments, @import, @charset, @namespace, @font-face and @document go;
//   - expression(), behavior, -moz-binding and script URLs go;
//   - url() references are handled like images: inline parts stay, remote
//     ones go through the proxy or become "none";
//   - inside @media, @supports and @container no resource is loaded at all,
//     because which one loads would tell the sender the reader's screen
//     size, colour scheme or browser (CSS fingerprinting);
//   - "<" is escaped, so a style sheet cannot end its <style> element.
func sanitizeCSS(css string, s *sanitizer, inline bool) string {
	css = stripComments(css)
	var out strings.Builder
	depth := 0
	var conditional []int // depths at which conditional blocks were opened
	n := len(css)
	for i := 0; i < n; {
		c := css[i]
		switch {
		case c == '"' || c == '\'':
			j := endOfString(css, i)
			out.WriteString(strings.ReplaceAll(css[i:j], "<", `\3c `))
			i = j
		case c == '@' && !inline:
			name := atName(css, i+1)
			switch name {
			case "import", "charset", "namespace":
				i = skipStatement(css, i)
				if name == "import" {
					s.remote++
				}
			case "font-face", "document", "-moz-document":
				i = skipBlock(css, i)
			case "media", "supports", "container":
				conditional = append(conditional, depth+1)
				out.WriteByte('@')
				i++
			default:
				out.WriteByte('@')
				i++
			}
		case c == '{':
			depth++
			out.WriteByte(c)
			i++
		case c == '}':
			if len(conditional) > 0 && conditional[len(conditional)-1] == depth {
				conditional = conditional[:len(conditional)-1]
			}
			if depth > 0 {
				depth--
			}
			out.WriteByte(c)
			i++
		case c == '<':
			out.WriteString(`\3c `)
			i++
		case c == '\\':
			// Escapes could spell forbidden words; keep only simple ones.
			if i+1 < n && strings.IndexByte(`0123456789abcdefABCDEF`, css[i+1]) >= 0 {
				out.WriteByte(' ')
				i++
				for i < n && strings.IndexByte(`0123456789abcdefABCDEF`, css[i]) >= 0 {
					i++
				}
			} else {
				i += 2
			}
		case hasFold(css[i:], "url("):
			j, arg := urlArg(css, i+4)
			u := ""
			if len(conditional) == 0 {
				u = s.resource(arg, "image")
			} else if isRemote(arg) {
				s.remote++ // counted, never loaded
			}
			if u == "" {
				out.WriteString("none")
			} else {
				out.WriteString(`url("` + cssQuote(u) + `")`)
			}
			i = j
		case hasFold(css[i:], "image-set(") || hasFold(css[i:], "-webkit-image-set("):
			// Image sets pick a file by screen density: replace them.
			i = skipParens(css, strings.IndexByte(css[i:], '(')+i)
			out.WriteString("none")
		case hasFold(css[i:], "expression(") || hasFold(css[i:], "javascript:") || hasFold(css[i:], "vbscript:") ||
			hasFold(css[i:], "behavior") || hasFold(css[i:], "-moz-binding"):
			out.WriteString("invalid")
			i += 6
			for i < n && (isLetter(css[i]) || css[i] == '-' || css[i] == ':') {
				i++
			}
		case (c >= '0' && c <= '9' || c == '.') && (i == 0 || !isLetter(css[i-1]) && css[i-1] != '-' && css[i-1] != '_'):
			// Lengths relative to the viewport would grow with the frame,
			// which is sized to its content: give them a fixed size.
			j := i
			for j < n && (css[j] >= '0' && css[j] <= '9' || css[j] == '.') {
				j++
			}
			if unit, ok := viewportUnit(css[j:]); ok && strings.ContainsAny(css[i:j], "0123456789") {
				out.WriteString("calc(" + css[i:j] + " * 8px)")
				i = j + len(unit)
			} else {
				out.WriteString(css[i:j])
				i = j
			}
		default:
			out.WriteByte(c)
			i++
		}
	}
	return strings.TrimSpace(out.String())
}

// viewportUnit reports a viewport-relative unit (vh, vmin, dvh, ...) at the
// start of s, not followed by more of a word.
func viewportUnit(s string) (string, bool) {
	for _, u := range []string{"vmin", "vmax", "svh", "lvh", "dvh", "vh", "vb"} {
		if hasFold(s, u) && (len(s) == len(u) || !isLetter(s[len(u)]) && s[len(u)] != '-') {
			return s[:len(u)], true
		}
	}
	return "", false
}

func hasFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func stripComments(css string) string {
	var b strings.Builder
	for i := 0; i < len(css); {
		switch {
		case css[i] == '"' || css[i] == '\'':
			j := endOfString(css, i)
			b.WriteString(css[i:j])
			i = j
		case strings.HasPrefix(css[i:], "/*"):
			end := strings.Index(css[i+2:], "*/")
			if end < 0 {
				return b.String()
			}
			b.WriteByte(' ')
			i += 2 + end + 2
		default:
			b.WriteByte(css[i])
			i++
		}
	}
	return b.String()
}

// endOfString returns the index after the string starting at i.
func endOfString(css string, i int) int {
	q := css[i]
	for j := i + 1; j < len(css); j++ {
		switch css[j] {
		case '\\':
			j++
		case q, '\n':
			return j + 1
		}
	}
	return len(css)
}

func atName(css string, i int) string {
	j := i
	for j < len(css) && (isLetter(css[j]) || css[j] == '-') {
		j++
	}
	return strings.ToLower(css[i:j])
}

// skipStatement skips an at-rule ending in ';' (or a block).
func skipStatement(css string, i int) int {
	for j := i; j < len(css); j++ {
		switch css[j] {
		case '"', '\'':
			j = endOfString(css, j) - 1
		case ';':
			return j + 1
		case '{':
			return skipBlock(css, j)
		}
	}
	return len(css)
}

// skipBlock skips to the end of the next {...} block.
func skipBlock(css string, i int) int {
	depth := 0
	for j := i; j < len(css); j++ {
		switch css[j] {
		case '"', '\'':
			j = endOfString(css, j) - 1
		case '{':
			depth++
		case '}':
			depth--
			if depth <= 0 {
				return j + 1
			}
		case ';':
			if depth == 0 {
				return j + 1
			}
		}
	}
	return len(css)
}

func skipParens(css string, i int) int {
	depth := 0
	for j := i; j < len(css); j++ {
		switch css[j] {
		case '"', '\'':
			j = endOfString(css, j) - 1
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return j + 1
			}
		}
	}
	return len(css)
}

// urlArg reads the argument of url( starting at i and returns the index
// after the closing parenthesis.
func urlArg(css string, i int) (int, string) {
	for i < len(css) && isSpace(css[i]) {
		i++
	}
	if i < len(css) && (css[i] == '"' || css[i] == '\'') {
		j := endOfString(css, i)
		arg := strings.Trim(css[i:j], `"'`)
		k := strings.IndexByte(css[j:], ')')
		if k < 0 {
			return len(css), arg
		}
		return j + k + 1, arg
	}
	k := strings.IndexByte(css[i:], ')')
	if k < 0 {
		return len(css), strings.TrimSpace(css[i:])
	}
	return i + k + 1, strings.TrimSpace(css[i : i+k])
}

// cssQuote makes a URL safe inside url("...").
func cssQuote(u string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", "", "\r", "", "<", `\3c `)
	return r.Replace(u)
}
