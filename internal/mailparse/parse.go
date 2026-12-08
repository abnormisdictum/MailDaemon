// Package mailparse turns raw RFC 5322 / MIME bytes into structured data
// without ever failing.
//
// Losslessness rule: the raw bytes are the source of truth and are always
// kept. Everything here is derived from them: every header field (in order,
// duplicates included, with its exact raw bytes), every MIME part (with byte
// offsets into the raw message and its decoded content), and convenience
// fields for listing and search. Anything malformed is recorded in Errors
// next to the data it concerns; nothing is dropped and nothing aborts.
package mailparse

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"mime"
	"net/mail"
	"strconv"
	"strings"
	"time"
)

const (
	maxDepth = 30
	maxParts = 5000
)

// Header is one header field.
type Header struct {
	Name  string // field name as written (valid UTF-8)
	Value string // unfolded, RFC 2047 decoded (valid UTF-8)
	Raw   []byte // the complete field exactly as received, folding and line ending included
}

// Part is one MIME entity. The root part is the message itself.
type Part struct {
	Path              string // "" for the root, then "1", "1.2", ...
	ContentType       string // lowercase media type, e.g. "text/plain"
	Params            map[string]string
	Disposition       string // lowercase, e.g. "attachment"; "" if absent
	DispositionParams map[string]string
	Filename          string
	ContentID         string
	Description       string
	TransferEncoding  string // lowercase
	Charset           string
	Headers           []Header

	// Offsets into Message.Raw: the part spans [RawStart, RawEnd); its body
	// starts at BodyStart.
	RawStart, BodyStart, RawEnd int

	Preamble, Epilogue []byte // multipart only: text before the first and after the last boundary

	Multipart bool
	Content   []byte // leaf parts: the body after transfer decoding
	Text      string // text/* leaf parts: Content converted to UTF-8
	IsText    bool
	Children  []*Part
	Errors    []string
}

// Address is one parsed address from an address header.
type Address struct {
	Field   string // "from", "to", "cc", "bcc", "reply-to", "sender"
	Name    string
	Address string
}

// Message is a parsed message.
type Message struct {
	Raw            []byte
	Root           *Part
	Subject        string
	MessageID      string
	InReplyTo      string
	References     string
	Date           *time.Time
	Addresses      []Address
	TextBody       string
	Snippet        string
	HasAttachments bool
	Importance     int      // as the sender set it: 1 high, -1 low, 0 normal or unset
	Errors         []string // every error in the message, prefixed with its part path
}

// importance reads X-Priority (1-2 high, 4-5 low) and Importance (high, low).
func importance(h []Header) int {
	for _, f := range h {
		v := strings.ToLower(strings.TrimSpace(f.Value))
		switch strings.ToLower(f.Name) {
		case "x-priority":
			if v != "" && (v[0] == '1' || v[0] == '2') {
				return 1
			}
			if v != "" && (v[0] == '4' || v[0] == '5') {
				return -1
			}
		case "importance":
			if v == "high" {
				return 1
			}
			if v == "low" {
				return -1
			}
		}
	}
	return 0
}

var wordDecoder = &mime.WordDecoder{CharsetReader: charsetReader}

// Parse parses raw. It never fails and never panics on malformed input.
func Parse(raw []byte) (m *Message) {
	m = &Message{Raw: raw}
	defer func() {
		if r := recover(); r != nil { // defensive: a parser bug must not lose the message
			m.Root = &Part{ContentType: "application/octet-stream", RawEnd: len(raw), Content: raw}
			m.Errors = append(m.Errors, fmt.Sprintf("parser failure: %v; message stored unparsed", r))
		}
	}()

	count := 0
	m.Root = parsePart(raw, 0, len(raw), "", 0, "text/plain", &count)
	m.collect(m.Root)

	h := m.Root.Headers
	m.Subject = first(h, "subject")
	m.MessageID = strings.TrimSpace(first(h, "message-id"))
	m.InReplyTo = strings.TrimSpace(first(h, "in-reply-to"))
	m.References = strings.TrimSpace(first(h, "references"))
	if d := first(h, "date"); d != "" {
		if t, err := mail.ParseDate(d); err == nil {
			t = t.UTC()
			m.Date = &t
		} else {
			m.Errors = append(m.Errors, "Date header could not be parsed: "+clean(d))
		}
	}
	for _, f := range []string{"from", "sender", "reply-to", "to", "cc", "bcc"} {
		for _, hv := range all(h, f) {
			addrs, err := parseAddresses(f, hv)
			m.Addresses = append(m.Addresses, addrs...)
			if err != nil {
				m.Errors = append(m.Errors, err.Error())
			}
		}
	}

	text, html := findBodies(m.Root)
	switch {
	case text != nil:
		m.TextBody = text.Text
	case html != nil:
		m.TextBody = htmlToText(html.Text)
	}
	m.Snippet = snippet(m.TextBody, 200)
	m.HasAttachments = hasAttachments(m.Root)
	m.Importance = importance(m.Root.Headers)
	return m
}

func (m *Message) collect(p *Part) {
	for _, e := range p.Errors {
		where := "message"
		if p.Path != "" {
			where = "part " + p.Path
		}
		m.Errors = append(m.Errors, where+": "+e)
	}
	for _, c := range p.Children {
		m.collect(c)
	}
}

// first returns the decoded value of the first header named name.
func first(h []Header, name string) string {
	for _, f := range h {
		if strings.EqualFold(f.Name, name) {
			return f.Value
		}
	}
	return ""
}

func all(h []Header, name string) []string {
	var out []string
	for _, f := range h {
		if strings.EqualFold(f.Name, name) {
			out = append(out, f.Value)
		}
	}
	return out
}

// rawValue returns the unfolded but undecoded value of the first header named
// name. Structured headers (Content-Type, addresses) are parsed from this.
func rawValue(h []Header, name string) string {
	for _, f := range h {
		if strings.EqualFold(f.Name, name) {
			_, v, _ := bytes.Cut(f.Raw, []byte(":"))
			return clean(strings.TrimSpace(unfold(string(v))))
		}
	}
	return ""
}

// ---- headers ----

// splitHeaders parses the header section of b. It returns the fields and the
// offset where the body starts.
func splitHeaders(b []byte) (fields []Header, bodyStart int, errs []string) {
	pos := 0
	for pos < len(b) {
		end := bytes.IndexByte(b[pos:], '\n')
		lineEnd := len(b)
		if end >= 0 {
			lineEnd = pos + end + 1
		}
		line := b[pos:lineEnd]
		content := bytes.TrimRight(line, "\r\n")

		if len(content) == 0 { // blank line: the body starts after it
			return nameFields(fields, errs, lineEnd)
		}
		if (content[0] == ' ' || content[0] == '\t') && len(fields) > 0 {
			last := &fields[len(fields)-1]
			last.Raw = b[pos-len(last.Raw) : lineEnd]
			pos = lineEnd
			continue
		}
		colon := bytes.IndexByte(content, ':')
		if colon <= 0 || !validFieldName(content[:colon]) {
			if pos == 0 && bytes.HasPrefix(content, []byte("From ")) { // mbox separator line
				errs = append(errs, "mbox \"From \" line before the headers kept as a header named \"\"")
				fields = append(fields, Header{Name: "", Value: clean(string(content)), Raw: line})
				pos = lineEnd
				continue
			}
			errs = append(errs, "header section ended without a blank line; the rest is treated as body")
			return nameFields(fields, errs, pos)
		}
		fields = append(fields, Header{Raw: line})
		pos = lineEnd
	}
	return nameFields(fields, errs, len(b))
}

// nameFields fills in each field's name and decoded value from its raw bytes.
func nameFields(fields []Header, errs []string, bodyStart int) ([]Header, int, []string) {
	for i := range fields {
		f := &fields[i]
		if f.Name == "" && f.Value != "" {
			continue // mbox line
		}
		name, value, _ := bytes.Cut(f.Raw, []byte(":"))
		f.Name = clean(string(name))
		v := strings.TrimSpace(unfold(string(value)))
		if dec, err := wordDecoder.DecodeHeader(v); err == nil {
			f.Value = clean(dec)
		} else {
			f.Value = clean(v)
			errs = append(errs, fmt.Sprintf("header %s: %v; shown undecoded", f.Name, err))
		}
	}
	return fields, bodyStart, errs
}

func validFieldName(n []byte) bool {
	for _, c := range n {
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}

func unfold(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\n ", " ")
	s = strings.ReplaceAll(s, "\n\t", "\t")
	return strings.TrimRight(s, "\r\n")
}

// ---- parts ----

func parsePart(raw []byte, start, end int, path string, depth int, defaultType string, count *int) *Part {
	*count++
	p := &Part{Path: path, RawStart: start, RawEnd: end}
	fields, bodyRel, errs := splitHeaders(raw[start:end])
	p.Headers, p.BodyStart, p.Errors = fields, start+bodyRel, errs

	// Content-Type
	p.ContentType = defaultType
	p.Params = map[string]string{}
	if ct := rawValue(fields, "content-type"); ct != "" {
		mt, params, err := mime.ParseMediaType(ct)
		if err != nil && mt == "" {
			p.Errors = append(p.Errors, fmt.Sprintf("Content-Type %q could not be parsed (%v); treated as %s", ct, err, defaultType))
		} else {
			if err != nil {
				p.Errors = append(p.Errors, fmt.Sprintf("Content-Type parameters partly invalid: %v", err))
			}
			p.ContentType = strings.ToLower(mt)
			p.Params = decodeParams(params)
		}
	}
	p.Charset = p.Params["charset"]
	p.TransferEncoding = strings.ToLower(strings.TrimSpace(rawValue(fields, "content-transfer-encoding")))
	p.ContentID = strings.TrimSpace(first(fields, "content-id"))
	p.Description = first(fields, "content-description")

	// Content-Disposition
	p.DispositionParams = map[string]string{}
	if cd := rawValue(fields, "content-disposition"); cd != "" {
		disp, params, err := mime.ParseMediaType(cd)
		if err != nil && disp == "" {
			p.Errors = append(p.Errors, fmt.Sprintf("Content-Disposition %q could not be parsed: %v", cd, err))
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(cd)), "attachment") {
				p.Disposition = "attachment"
			}
		} else {
			p.Disposition = strings.ToLower(disp)
			p.DispositionParams = decodeParams(params)
		}
	}
	p.Filename = p.DispositionParams["filename"]
	if p.Filename == "" {
		p.Filename = p.Params["name"]
	}

	switch {
	case strings.HasPrefix(p.ContentType, "multipart/") && depth < maxDepth:
		boundary := p.Params["boundary"]
		if boundary == "" {
			p.Errors = append(p.Errors, "multipart without a boundary; stored as a single part")
			decodeLeaf(raw, p)
			return p
		}
		p.Multipart = true
		childType := "text/plain"
		if p.ContentType == "multipart/digest" {
			childType = "message/rfc822"
		}
		pre, parts, epi, closed := splitMultipart(raw[p.BodyStart:end], boundary)
		p.Preamble = pre
		p.Epilogue = epi
		if !closed {
			p.Errors = append(p.Errors, "closing boundary missing; the last part runs to the end")
		}
		for i, r := range parts {
			if *count >= maxParts {
				p.Errors = append(p.Errors, fmt.Sprintf("more than %d parts; the rest are only in the raw message", maxParts))
				break
			}
			p.Children = append(p.Children, parsePart(raw, p.BodyStart+r[0], p.BodyStart+r[1], join(path, i+1), depth+1, childType, count))
		}
	case (p.ContentType == "message/rfc822" || p.ContentType == "message/global") && depth < maxDepth && isIdentity(p.TransferEncoding):
		// An attached message: parse it as a nested entity.
		p.Multipart = true
		p.Children = []*Part{parsePart(raw, p.BodyStart, end, join(path, 1), depth+1, "text/plain", count)}
	default:
		if depth >= maxDepth {
			p.Errors = append(p.Errors, fmt.Sprintf("nesting deeper than %d; stored undecoded", maxDepth))
		}
		decodeLeaf(raw, p)
	}
	return p
}

func join(path string, n int) string {
	if path == "" {
		return strconv.Itoa(n)
	}
	return path + "." + strconv.Itoa(n)
}

func isIdentity(cte string) bool {
	return cte == "" || cte == "7bit" || cte == "8bit" || cte == "binary"
}

func decodeParams(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		// Many mailers put RFC 2047 encoded words in parameters, against the spec.
		if strings.Contains(v, "=?") {
			if dec, err := wordDecoder.DecodeHeader(v); err == nil {
				v = dec
			}
		}
		out[clean(strings.ToLower(k))] = clean(v)
	}
	return out
}

// splitMultipart splits a multipart body by boundary. Offsets are relative to b.
func splitMultipart(b []byte, boundary string) (preamble []byte, parts [][2]int, epilogue []byte, closed bool) {
	delim := []byte("--" + boundary)
	partStart := -1
	pos := 0
	for pos <= len(b) {
		nl := bytes.IndexByte(b[pos:], '\n')
		lineEnd := len(b)
		if nl >= 0 {
			lineEnd = pos + nl + 1
		}
		line := bytes.TrimRight(b[pos:lineEnd], " \t\r\n")
		if bytes.HasPrefix(line, delim) {
			rest := line[len(delim):]
			isClose := bytes.Equal(rest, []byte("--"))
			if isClose || len(rest) == 0 {
				// The line ending before the delimiter belongs to the delimiter.
				contentEnd := pos
				if contentEnd > 0 && b[contentEnd-1] == '\n' {
					contentEnd--
					if contentEnd > 0 && b[contentEnd-1] == '\r' {
						contentEnd--
					}
				}
				if partStart < 0 {
					preamble = b[:contentEnd]
				} else {
					parts = append(parts, [2]int{partStart, max(partStart, contentEnd)})
				}
				if isClose {
					return preamble, parts, b[lineEnd:], true
				}
				partStart = lineEnd
			}
		}
		if nl < 0 {
			break
		}
		pos = lineEnd
	}
	if partStart >= 0 {
		parts = append(parts, [2]int{partStart, len(b)})
	} else {
		preamble = b
	}
	return preamble, parts, nil, false
}

// decodeLeaf undoes the transfer encoding and, for text, the charset.
func decodeLeaf(raw []byte, p *Part) {
	body := raw[p.BodyStart:p.RawEnd]
	switch p.TransferEncoding {
	case "base64":
		var errMsg string
		p.Content, errMsg = decodeBase64(body)
		if errMsg != "" {
			p.Errors = append(p.Errors, errMsg)
		}
	case "quoted-printable":
		var bad int
		p.Content, bad = decodeQP(body)
		if bad > 0 {
			p.Errors = append(p.Errors, fmt.Sprintf("%d invalid quoted-printable sequence(s) kept literally", bad))
		}
	case "", "7bit", "8bit", "binary":
		p.Content = body
	default:
		p.Content = body
		p.Errors = append(p.Errors, fmt.Sprintf("unknown transfer encoding %q; content stored undecoded", p.TransferEncoding))
	}
	if strings.HasPrefix(p.ContentType, "text/") {
		p.IsText = true
		text, err := toUTF8(p.Content, p.Charset)
		p.Text = text
		if err != nil {
			p.Errors = append(p.Errors, err.Error())
		}
	}
}

func decodeBase64(b []byte) ([]byte, string) {
	clean := make([]byte, 0, len(b))
	junk := 0
	for _, c := range b {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '+', c == '/':
			clean = append(clean, c)
		case c == '=', c == '\r', c == '\n', c == ' ', c == '\t':
		default:
			junk++
		}
	}
	msg := ""
	if junk > 0 {
		msg = fmt.Sprintf("%d invalid base64 character(s) ignored", junk)
	}
	if len(clean)%4 == 1 {
		clean = clean[:len(clean)-1]
		msg = strings.TrimPrefix(msg+"; truncated base64 data", "; ")
	}
	out, err := base64.RawStdEncoding.DecodeString(string(clean))
	if err != nil {
		return out, "base64 could not be decoded: " + err.Error()
	}
	return out, msg
}

func decodeQP(b []byte) ([]byte, int) {
	out := make([]byte, 0, len(b))
	bad := 0
	for len(b) > 0 {
		nl := bytes.IndexByte(b, '\n')
		var line, ending []byte
		if nl < 0 {
			line, b = b, nil
		} else {
			line, ending, b = b[:nl], []byte("\n"), b[nl+1:]
			if len(line) > 0 && line[len(line)-1] == '\r' {
				line, ending = line[:len(line)-1], []byte("\r\n")
			}
		}
		line = bytes.TrimRight(line, " \t") // transport padding
		soft := len(line) > 0 && line[len(line)-1] == '='
		if soft {
			line = line[:len(line)-1]
		}
		for i := 0; i < len(line); i++ {
			if line[i] == '=' && i+2 < len(line) && isHex(line[i+1]) && isHex(line[i+2]) {
				out = append(out, unhex(line[i+1])<<4|unhex(line[i+2]))
				i += 2
				continue
			}
			if line[i] == '=' {
				bad++
			}
			out = append(out, line[i])
		}
		if !soft {
			out = append(out, ending...)
		}
	}
	return out, bad
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}

// ---- addresses and bodies ----

var addrParser = &mail.AddressParser{WordDecoder: wordDecoder}

func parseAddresses(field, value string) ([]Address, error) {
	if strings.TrimSpace(value) == "" || strings.TrimSpace(value) == "undisclosed-recipients:;" {
		return nil, nil
	}
	list, err := addrParser.ParseList(value)
	if err == nil {
		out := make([]Address, len(list))
		for i, a := range list {
			out[i] = Address{Field: field, Name: clean(a.Name), Address: clean(a.Address)}
		}
		return out, nil
	}
	// Fall back to one address at a time; keep whatever cannot be parsed as a name.
	var out []Address
	for _, piece := range strings.Split(value, ",") {
		piece = strings.TrimSpace(piece)
		if piece == "" {
			continue
		}
		if a, err := addrParser.Parse(piece); err == nil {
			out = append(out, Address{Field: field, Name: clean(a.Name), Address: clean(a.Address)})
		} else {
			out = append(out, Address{Field: field, Name: clean(piece)})
		}
	}
	return out, fmt.Errorf("%s header partly unparsable (%v); unparsable entries kept as names", field, err)
}

func isAttachment(p *Part) bool {
	return p.Disposition == "attachment" || (p.Filename != "" && p.Disposition != "inline")
}

// findBodies returns the first displayable text/plain and text/html leaves.
func findBodies(p *Part) (text, html *Part) {
	var walk func(*Part)
	walk = func(p *Part) {
		if p.ContentType == "message/rfc822" || p.ContentType == "message/global" {
			return // do not show an attached message's text as the body
		}
		if !p.Multipart && !isAttachment(p) {
			if text == nil && (p.ContentType == "text/plain" || p.ContentType == "text/markdown" || p.ContentType == "text/x-markdown") {
				text = p
			}
			if html == nil && p.ContentType == "text/html" {
				html = p
			}
		}
		for _, c := range p.Children {
			walk(c)
		}
	}
	walk(p)
	return text, html
}

func hasAttachments(p *Part) bool {
	if p.Path != "" && (p.ContentType == "message/rfc822" || p.ContentType == "message/global") {
		return true
	}
	if !p.Multipart && isAttachment(p) {
		return true
	}
	for _, c := range p.Children {
		if hasAttachments(c) {
			return true
		}
	}
	return false
}

func snippet(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
