// Package safehtml turns an HTML email into a document that is safe and
// private to display.
//
// It parses the HTML itself and writes a new document from an allowlist of
// elements and attributes, so nothing it does not understand reaches the
// browser: no scripts, event handlers, forms, frames, plugins or SVG. For
// privacy it removes tracking pixels and tracking parameters in links, and
// every remote resource (image, stylesheet, background) is either dropped or
// rewritten to go through MailDaemon's proxy, so the sender never sees the
// reader's IP address, browser or screen.
//
// The sanitizer is one of three layers: the document is also served with a
// Content-Security-Policy that forbids scripts and any request to another
// host, and shown in a sandboxed iframe without scripts.
package safehtml

import (
	"html"
	"net/url"
	"strconv"
	"strings"
)

// Options says what to do with resource references.
type Options struct {
	// External allows remote images and stylesheets, through Proxy.
	External bool
	// Proxy returns the URL that fetches a remote resource through the
	// proxy; kind is "image" or "css". Required when External is set.
	Proxy func(rawURL, kind string) string
	// CID returns the URL of an inline part (cid: reference), or "".
	CID func(contentID string) string
	// Base resolves relative references (for a style sheet fetched from
	// a URL); nil drops them.
	Base *url.URL
}

// Result is a sanitized document.
type Result struct {
	Body     string // sanitized body content
	Styles   string // sanitized CSS from <style> elements
	Links    []string
	Remote   int // remote resources found (shown or not)
	Trackers int // tracking pixels removed
}

// Sanitize parses and rewrites an HTML email.
func Sanitize(src string, o Options) Result {
	s := &sanitizer{opt: o, in: src}
	s.run()
	return Result{Body: s.out.String(), Styles: s.css.String(), Links: s.links, Remote: s.remote, Trackers: s.trackers}
}

// Elements written as they are (with allowed attributes).
var allowed = setOf(`a abbr acronym address article aside b bdi bdo big blockquote br caption center cite code col
	colgroup dd del details dfn div dl dt em figcaption figure font footer h1 h2 h3 h4 h5 h6 header hr i img ins kbd
	label li main mark nav ol p pre q rp rt ruby s samp section small span strike strong sub summary sup table tbody
	td tfoot th thead time tr tt u ul var wbr`)

// Elements dropped together with everything inside them.
var dropWithContent = setOf(`script style title textarea xmp iframe noembed noframes noscript template object embed
	applet frame frameset svg math audio video canvas select option optgroup datalist map button`)

// Raw-text elements: their content is not HTML and ends at the closing tag.
var rawText = setOf(`script style title textarea xmp iframe noembed noframes noscript plaintext`)

var voidElements = setOf(`area base br col embed hr img input link meta param source track wbr`)

// Attributes allowed on any allowed element.
var allowedAttrs = setOf(`align valign bgcolor color width height border cellpadding cellspacing colspan rowspan
	dir lang title alt style class face size span start type reversed summary nowrap abbr scope headers datetime
	hspace vspace frame rules char charoff clear compact value open`)

func setOf(s string) map[string]bool {
	m := map[string]bool{}
	for _, f := range strings.Fields(s) {
		m[f] = true
	}
	return m
}

type sanitizer struct {
	opt      Options
	in       string
	pos      int
	out      strings.Builder
	css      strings.Builder
	links    []string
	open     []string // allowed elements written and not yet closed
	remote   int
	trackers int
}

func (s *sanitizer) run() {
	for s.pos < len(s.in) {
		i := strings.IndexByte(s.in[s.pos:], '<')
		if i < 0 {
			s.text(s.in[s.pos:])
			break
		}
		s.text(s.in[s.pos : s.pos+i])
		s.pos += i
		s.tag()
	}
	for i := len(s.open) - 1; i >= 0; i-- {
		s.out.WriteString("</" + s.open[i] + ">")
	}
}

// text writes character data. Entities are left for the browser to decode;
// they cannot form markup.
func (s *sanitizer) text(t string) {
	t = strings.ReplaceAll(t, "<", "&lt;")
	s.out.WriteString(strings.ReplaceAll(t, ">", "&gt;"))
}

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }

// tag handles the markup starting at s.pos, which is '<'.
func (s *sanitizer) tag() {
	in, p := s.in, s.pos
	switch {
	case strings.HasPrefix(in[p:], "<!--"):
		if end := strings.Index(in[p+4:], "-->"); end >= 0 {
			s.pos = p + 4 + end + 3
		} else {
			s.pos = len(in)
		}
	case strings.HasPrefix(in[p:], "<!") || strings.HasPrefix(in[p:], "<?"):
		s.skipPast('>')
	case strings.HasPrefix(in[p:], "</") && p+2 < len(in) && isLetter(in[p+2]):
		name := s.readName(p + 2)
		s.skipPast('>')
		s.endTag(name)
	case p+1 < len(in) && isLetter(in[p+1]):
		s.startTag()
	default:
		s.text("<")
		s.pos++
	}
}

func (s *sanitizer) skipPast(c byte) {
	if i := strings.IndexByte(s.in[s.pos:], c); i >= 0 {
		s.pos += i + 1
	} else {
		s.pos = len(s.in)
	}
}

// readName reads a tag or attribute name at i, lowercased, and moves past it.
func (s *sanitizer) readName(i int) string {
	j := i
	for j < len(s.in) && !isSpace(s.in[j]) && s.in[j] != '/' && s.in[j] != '>' && s.in[j] != '=' {
		j++
	}
	s.pos = j
	return strings.ToLower(s.in[i:j])
}

type attr struct{ name, value string }

func (s *sanitizer) startTag() {
	name := s.readName(s.pos + 1)
	var attrs []attr
	for s.pos < len(s.in) {
		c := s.in[s.pos]
		if isSpace(c) || c == '/' {
			s.pos++
			continue
		}
		if c == '>' {
			s.pos++
			break
		}
		an := s.readName(s.pos)
		if an == "" { // a stray '='
			s.pos++
			continue
		}
		for s.pos < len(s.in) && isSpace(s.in[s.pos]) {
			s.pos++
		}
		val := ""
		if s.pos < len(s.in) && s.in[s.pos] == '=' {
			s.pos++
			for s.pos < len(s.in) && isSpace(s.in[s.pos]) {
				s.pos++
			}
			if s.pos < len(s.in) && (s.in[s.pos] == '"' || s.in[s.pos] == '\'') {
				q := s.in[s.pos]
				end := strings.IndexByte(s.in[s.pos+1:], q)
				if end < 0 {
					val, s.pos = s.in[s.pos+1:], len(s.in)
				} else {
					val, s.pos = s.in[s.pos+1:s.pos+1+end], s.pos+2+end
				}
			} else {
				j := s.pos
				for j < len(s.in) && !isSpace(s.in[j]) && s.in[j] != '>' {
					j++
				}
				val, s.pos = s.in[s.pos:j], j
			}
		}
		if len(attrs) < 64 {
			attrs = append(attrs, attr{an, html.UnescapeString(val)})
		}
	}

	if rawText[name] {
		content := s.rawContent(name)
		if name == "style" {
			s.css.WriteString(sanitizeCSS(content, s, false))
			s.css.WriteString("\n")
		}
		return
	}
	if dropWithContent[name] {
		s.skipElement(name)
		return
	}
	switch name {
	case "link":
		s.link(attrs)
		return
	case "body":
		name = "div" // keep the body's colours and background on a wrapper
	case "input", "source", "track", "base", "meta", "param", "area":
		return
	}
	if name != "div" && !allowed[name] {
		return // unknown or unwanted element: drop the tag, keep its content
	}
	s.element(name, attrs)
}

// rawContent returns the text up to </name> and moves past it.
func (s *sanitizer) rawContent(name string) string {
	if name == "plaintext" {
		t := s.in[s.pos:]
		s.pos = len(s.in)
		return t
	}
	i := indexFold(s.in[s.pos:], "</"+name)
	if i < 0 {
		t := s.in[s.pos:]
		s.pos = len(s.in)
		return t
	}
	t := s.in[s.pos : s.pos+i]
	s.pos += i
	s.skipPast('>')
	return t
}

// skipElement skips to the matching end tag, counting nested ones.
func (s *sanitizer) skipElement(name string) {
	if voidElements[name] {
		return
	}
	depth := 1
	for depth > 0 && s.pos < len(s.in) {
		i := strings.IndexByte(s.in[s.pos:], '<')
		if i < 0 {
			s.pos = len(s.in)
			return
		}
		s.pos += i
		p := s.pos
		switch {
		case strings.HasPrefix(s.in[p:], "<!--"):
			s.tag()
		case strings.HasPrefix(s.in[p:], "</") && p+2 < len(s.in) && isLetter(s.in[p+2]):
			if s.readName(p+2) == name {
				depth--
			}
			s.skipPast('>')
		case p+1 < len(s.in) && isLetter(s.in[p+1]):
			n := s.readName(p + 1)
			s.skipPast('>')
			if n == name && !strings.HasSuffix(strings.TrimSpace(s.in[p:s.pos-1]), "/") {
				depth++
			} else if rawText[n] {
				s.rawContent(n)
			}
		default:
			s.pos++
		}
	}
}

func (s *sanitizer) endTag(name string) {
	if name == "body" {
		name = "div"
	}
	for i := len(s.open) - 1; i >= 0; i-- {
		if s.open[i] == name {
			for j := len(s.open) - 1; j >= i; j-- {
				s.out.WriteString("</" + s.open[j] + ">")
			}
			s.open = s.open[:i]
			return
		}
	}
}

func get(attrs []attr, name string) string {
	for _, a := range attrs {
		if a.name == name {
			return a.value
		}
	}
	return ""
}

func (s *sanitizer) element(name string, attrs []attr) {
	var b strings.Builder
	b.WriteString("<" + name)
	write := func(n, v string) { b.WriteString(" " + n + `="` + html.EscapeString(v) + `"`) }

	if name == "img" {
		src := s.resource(get(attrs, "src"), "image")
		if isTrackingPixel(attrs, get(attrs, "src")) {
			if isRemote(get(attrs, "src")) {
				s.trackers++
				s.remote--
			}
			return
		}
		if src != "" {
			write("src", src)
		} else {
			b.WriteString(` data-blocked=""`)
		}
	}
	if name == "a" {
		if href := cleanLink(get(attrs, "href")); href != "" {
			write("href", href)
			if !strings.HasPrefix(href, "#") {
				write("target", "_blank")
				write("rel", "noopener noreferrer")
				s.links = append(s.links, href)
			}
		}
	}
	for _, a := range attrs {
		switch {
		case a.name == "background":
			if u := s.resource(a.value, "image"); u != "" {
				write("background", u)
			}
		case a.name == "style":
			if css := sanitizeCSS(a.value, s, true); css != "" {
				write("style", css)
			}
		case allowedAttrs[a.name]:
			write(a.name, a.value)
		}
	}
	if voidElements[name] {
		b.WriteString(">")
		s.out.WriteString(b.String())
		return
	}
	b.WriteString(">")
	s.out.WriteString(b.String())
	if len(s.open) < 200 {
		s.open = append(s.open, name)
	} else {
		s.open = append(s.open[:len(s.open)-1], name)
	}
}

// link keeps external stylesheets, through the proxy.
func (s *sanitizer) link(attrs []attr) {
	if !strings.EqualFold(strings.TrimSpace(get(attrs, "rel")), "stylesheet") {
		return // prefetch, preconnect, icons and the like reveal the reader
	}
	href := get(attrs, "href")
	if !isRemote(href) {
		return
	}
	s.remote++
	if s.opt.External && s.opt.Proxy != nil {
		if u := s.opt.Proxy(href, "css"); u != "" {
			s.css.WriteString("@import url(\"" + cssQuote(u) + "\");\n")
		}
	}
}

func isRemote(u string) bool {
	u = strings.ToLower(strings.TrimSpace(u))
	return strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "//")
}

// resource rewrites an image reference: inline parts and small raster data
// URIs stay, remote ones go through the proxy or are dropped.
func (s *sanitizer) resource(raw, kind string) string {
	u := strings.TrimSpace(raw)
	low := strings.ToLower(u)
	switch {
	case strings.HasPrefix(low, "cid:"):
		if s.opt.CID != nil {
			id, _ := url.PathUnescape(u[4:])
			return s.opt.CID(id)
		}
	case strings.HasPrefix(low, "data:image/png") || strings.HasPrefix(low, "data:image/gif") ||
		strings.HasPrefix(low, "data:image/jpeg") || strings.HasPrefix(low, "data:image/jpg") ||
		strings.HasPrefix(low, "data:image/webp"):
		return u
	case u != "" && s.opt.Base != nil && !strings.Contains(strings.SplitN(u, "/", 2)[0], ":"):
		ref, err := s.opt.Base.Parse(u)
		if err != nil || (ref.Scheme != "http" && ref.Scheme != "https") {
			return ""
		}
		return s.resource(ref.String(), kind)
	case isRemote(u):
		s.remote++
		if strings.HasPrefix(u, "//") {
			u = "https:" + u
		}
		if s.opt.External && s.opt.Proxy != nil {
			return s.opt.Proxy(u, kind)
		}
	}
	return ""
}

// trackerPaths are URL fragments used by common open-tracking services.
var trackerPaths = []string{"/track/open", "/wf/open", "/open.php", "/open.aspx", "/open.gif", "/o.gif",
	"/e/o/", "/trk/", "/tracking/open", "/mail/open", "/pixel", "pixel.gif", "pixel.png", "/beacon", "/t.gif",
	"/imp?", "/email/open", "mailtrack", "/emimp/", "/ss/o/"}

// isTrackingPixel recognizes images that exist only to report that the
// message was opened: tiny or hidden images, and known tracking URLs.
func isTrackingPixel(attrs []attr, src string) bool {
	small := func(v string) bool {
		v = strings.TrimSuffix(strings.TrimSpace(strings.ToLower(v)), "px")
		n, err := strconv.Atoi(v)
		return err == nil && n <= 3
	}
	w, h := get(attrs, "width"), get(attrs, "height")
	if (w != "" && small(w)) && (h == "" || small(h)) || (h != "" && small(h) && w == "") {
		return true
	}
	for _, decl := range strings.Split(strings.ToLower(get(attrs, "style")), ";") {
		prop, val, ok := strings.Cut(decl, ":")
		if !ok {
			continue
		}
		prop = strings.TrimSpace(prop)
		val = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(val), "!important"))
		switch prop {
		case "display":
			if val == "none" {
				return true
			}
		case "visibility":
			if val == "hidden" {
				return true
			}
		case "opacity":
			if f, err := strconv.ParseFloat(val, 64); err == nil && f == 0 {
				return true
			}
		case "width", "height", "max-width", "max-height":
			if small(val) || val == "0" {
				return true
			}
		}
	}
	low := strings.ToLower(src)
	if isRemote(low) {
		for _, t := range trackerPaths {
			if strings.Contains(low, t) {
				return true
			}
		}
	}
	return false
}

// trackingParams are query parameters that only identify the reader or the
// campaign; links work the same without them.
var trackingParams = setOf(`fbclid gclid dclid gbraid wbraid msclkid yclid twclid ttclid li_fat_id igshid mc_cid
	mc_eid _hsenc _hsmi __hssc __hstc __hsfp hsctatracking mkt_tok vero_id vero_conv oly_anon_id oly_enc_id
	rb_clickid s_cid wickedid _openstat ml_subscriber ml_subscriber_hash sc_cid ncid cmpid`)

// cleanLink allows http(s), mailto and tel links and in-page anchors, and
// removes tracking parameters.
func cleanLink(raw string) string {
	u := strings.TrimSpace(raw)
	if strings.HasPrefix(u, "#") {
		return u
	}
	low := strings.ToLower(u)
	if strings.HasPrefix(low, "mailto:") || strings.HasPrefix(low, "tel:") {
		return u
	}
	if strings.HasPrefix(low, "//") {
		u = "https:" + u
	} else if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
		return ""
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" {
		return ""
	}
	q := parsed.Query()
	changed := false
	for k := range q {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "utm_") || trackingParams[lk] {
			q.Del(k)
			changed = true
		}
	}
	if changed {
		parsed.RawQuery = q.Encode()
	}
	return parsed.String()
}

// CleanLink is cleanLink for other packages (the Markdown view).
func CleanLink(raw string) string { return cleanLink(raw) }

// indexFold is strings.Index ignoring ASCII case; needle is lowercase.
func indexFold(hay, needle string) int {
	for i := 0; i+len(needle) <= len(hay); i++ {
		j := strings.IndexByte(hay[i:], '<')
		if j < 0 {
			return -1
		}
		i += j
		if i+len(needle) <= len(hay) && strings.EqualFold(hay[i:i+len(needle)], needle) {
			return i
		}
	}
	return -1
}

// SanitizeCSS sanitizes a style sheet fetched on its own (through the
// proxy), with the same rules as <style> elements.
func SanitizeCSS(css string, o Options) string {
	s := &sanitizer{opt: o}
	return sanitizeCSS(css, s, false)
}

// baseCSS gives unstyled mail readable defaults. Mail is written for a light
// background, so the document keeps one in dark mode too.
const baseCSS = `html{color-scheme:light}
body{margin:0;padding:12px 16px;font:15px/1.5 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif;color:#1b1e24;background:#fff;overflow-wrap:anywhere}
img{max-width:100%;height:auto}img[data-blocked]{background:#eef1f5}
pre{white-space:pre-wrap}table{border-collapse:collapse}`

// fitCSS comes after the mail's own styles. The reader makes the frame as
// tall as the message, so the message must not scroll on its own: the page
// gets one scrollbar, not two.
const fitCSS = `html:root{height:auto!important;min-height:0!important;max-height:none!important;overflow-y:hidden!important;overflow-x:auto!important}
html:root>body{height:auto!important;min-height:0!important;max-height:none!important;overflow:visible!important;position:static!important}`

// scrollCSS is fitCSS for a view of fixed height, such as the phone app's:
// the message scrolls itself, even if its own styles forbid that.
const scrollCSS = `html:root{height:auto!important;min-height:0!important;max-height:none!important;overflow-y:auto!important;overflow-x:auto!important}
html:root>body{height:auto!important;min-height:0!important;max-height:none!important;overflow:visible!important;position:static!important}`

// Document returns the complete HTML document to serve, sized to its
// content for a frame as tall as the message (the web reader).
func (r Result) Document() string { return r.document(fitCSS) }

// ScrollingDocument returns the document for a view of fixed height, in
// which the message scrolls.
func (r Result) ScrollingDocument() string { return r.document(scrollCSS) }

func (r Result) document(layout string) string {
	return "<!doctype html><html><head><meta charset=\"utf-8\"><meta name=\"referrer\" content=\"no-referrer\">" +
		"<meta name=\"viewport\" content=\"width=device-width\"><style>" + baseCSS + "</style><style>" + r.Styles +
		"</style><style>" + layout + "</style></head><body>" + r.Body + "</body></html>"
}
