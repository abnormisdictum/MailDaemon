package mailclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// IMAP is a minimal IMAP4rev1 client: enough to list mailboxes and download
// messages without changing anything on the server (EXAMINE + BODY.PEEK).
type IMAP struct {
	conn     net.Conn
	r        *bufio.Reader
	tag      int
	caps     map[string]bool
	maxBytes int64
	tagged   *imapResp // the tagged completion of the last command
}

// HasCap reports whether the server announced a capability.
func (c *IMAP) HasCap(name string) bool { return c.caps[strings.ToUpper(name)] }

// ErrUnsupported is returned when the server lacks a needed extension.
var ErrUnsupported = errors.New("the server does not support this operation")

// imapResp is one server response.
type imapResp struct {
	tag    string // "*", "+", or a command tag
	kind   string // OK, NO, BAD, BYE, PREAUTH, EXISTS, FETCH, LIST, SEARCH, CAPABILITY, ...
	num    int64  // for "* n EXISTS" / "* n FETCH"
	code   string // response code inside [...] for status responses
	text   string // human-readable text for status responses
	fields []any  // parsed data: string, []byte (literal), []any (list), nil (NIL)
}

// DialIMAP connects, upgrades with STARTTLS if requested and reads the
// greeting. maxBytes limits the size of a single message.
func DialIMAP(ctx context.Context, d Dialer, ep Endpoint, maxBytes int64) (*IMAP, error) {
	conn, err := d.dialSecurity(ctx, ep)
	if err != nil {
		return nil, err
	}
	c := &IMAP{conn: conn, r: bufio.NewReaderSize(conn, 64<<10), maxBytes: maxBytes}
	greet, err := c.read()
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("no IMAP greeting: %w", err)
	}
	if greet.tag != "*" || (greet.kind != "OK" && greet.kind != "PREAUTH") {
		conn.Close()
		return nil, fmt.Errorf("server refused the connection: %s %s", greet.kind, greet.text)
	}
	if err := c.capability(); err != nil {
		conn.Close()
		return nil, err
	}
	if ep.Security == SecuritySTARTTLS {
		if !c.caps["STARTTLS"] {
			conn.Close()
			return nil, errors.New("server does not offer STARTTLS; choose SSL/TLS or another port")
		}
		if _, err := c.cmd("STARTTLS"); err != nil {
			conn.Close()
			return nil, err
		}
		tc, err := upgradeTLS(ctx, conn, ep.Host)
		if err != nil {
			return nil, err
		}
		c.conn, c.r = tc, bufio.NewReaderSize(tc, 64<<10)
		if err := c.capability(); err != nil {
			tc.Close()
			return nil, err
		}
	}
	return c, nil
}

// Close logs out and closes the connection.
func (c *IMAP) Close() error {
	_ = c.conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = c.cmd("LOGOUT")
	return c.conn.Close()
}

func (c *IMAP) capability() error {
	resps, err := c.cmd("CAPABILITY")
	if err != nil {
		return err
	}
	c.caps = map[string]bool{}
	for _, r := range resps {
		if r.kind == "CAPABILITY" {
			for _, f := range r.fields {
				if s, ok := f.(string); ok {
					c.caps[strings.ToUpper(s)] = true
				}
			}
		}
	}
	return nil
}

// Authenticate signs in with XOAUTH2 when ep has a token, else with the password.
func (c *IMAP) Authenticate(ep Endpoint) error {
	if ep.OAuthToken == "" {
		return c.Login(ep.Username, ep.Password)
	}
	if err := noCRLF("username", ep.Username); err != nil {
		return err
	}
	ir := base64.StdEncoding.EncodeToString(xoauth2(ep.Username, ep.OAuthToken))
	_, err := c.run([]any{"AUTHENTICATE XOAUTH2"}, saslOnce(ir))
	return c.signedIn(authErr(err))
}

// signedIn reads the capabilities again after a successful sign-in. Servers
// may announce more once the user is known (Gmail lists MOVE, UIDPLUS and
// CONDSTORE only then), and RFC 3501 tells clients not to rely on the list
// from before.
func (c *IMAP) signedIn(err error) error {
	if err != nil {
		return err
	}
	return c.capability()
}

// saslOnce answers the first continuation with the initial response and any
// further one (an error report) with an empty line, as SASL requires.
func saslOnce(initial string) func() []byte {
	sent := false
	return func() []byte {
		if sent {
			return []byte("\r\n")
		}
		sent = true
		return []byte(initial + "\r\n")
	}
}

// Login authenticates with AUTHENTICATE PLAIN when offered, else LOGIN.
func (c *IMAP) Login(user, pass string) error {
	if err := noCRLF("username", user); err != nil {
		return err
	}
	if err := noCRLF("password", pass); err != nil {
		return err
	}
	if c.caps["AUTH=PLAIN"] {
		ir := base64.StdEncoding.EncodeToString([]byte("\x00" + user + "\x00" + pass))
		_, err := c.run([]any{"AUTHENTICATE PLAIN"}, saslOnce(ir))
		return c.signedIn(authErr(err))
	}
	if c.caps["LOGINDISABLED"] {
		return errors.New("server refuses passwords on an unencrypted connection; use SSL/TLS or STARTTLS")
	}
	_, err := c.run([]any{"LOGIN ", astring(user), " ", astring(pass)}, nil)
	return c.signedIn(authErr(err))
}

func authErr(err error) error {
	if err != nil {
		return fmt.Errorf("sign-in failed: %w", err)
	}
	return nil
}

// ImapMailbox is a mailbox as listed by the server.
type ImapMailbox struct {
	Name       string // as the server names it (modified UTF-7)
	Delimiter  string
	Attributes []string
}

// List returns every mailbox.
func (c *IMAP) List() ([]ImapMailbox, error) {
	resps, err := c.cmd(`LIST "" "*"`)
	if err != nil {
		return nil, err
	}
	var out []ImapMailbox
	for _, r := range resps {
		if r.kind != "LIST" || len(r.fields) < 3 {
			continue
		}
		mb := ImapMailbox{Delimiter: asString(r.fields[1]), Name: asString(r.fields[2])}
		if attrs, ok := r.fields[0].([]any); ok {
			for _, a := range attrs {
				mb.Attributes = append(mb.Attributes, asString(a))
			}
		}
		out = append(out, mb)
	}
	return out, nil
}

// MailboxStatus is the result of EXAMINE or SELECT.
type MailboxStatus struct {
	UIDValidity   int64
	UIDNext       int64
	Exists        int64
	HighestModSeq int64 // 0 when the server does not support CONDSTORE
}

// Examine opens a mailbox read-only.
func (c *IMAP) Examine(name string) (*MailboxStatus, error) { return c.open("EXAMINE ", name) }

// Select opens a mailbox read-write, for changing it.
func (c *IMAP) Select(name string) (*MailboxStatus, error) { return c.open("SELECT ", name) }

func (c *IMAP) open(cmd, name string) (*MailboxStatus, error) {
	parts := []any{cmd, astring(name)}
	if c.caps["CONDSTORE"] {
		parts = append(parts, " (CONDSTORE)")
	}
	resps, err := c.run(parts, nil)
	if err != nil {
		return nil, err
	}
	st := &MailboxStatus{}
	for _, r := range resps {
		switch r.kind {
		case "EXISTS":
			st.Exists = r.num
		case "OK":
			f := strings.Fields(r.code)
			if len(f) == 2 {
				n, _ := strconv.ParseInt(f[1], 10, 64)
				switch strings.ToUpper(f[0]) {
				case "UIDVALIDITY":
					st.UIDValidity = n
				case "UIDNEXT":
					st.UIDNext = n
				case "HIGHESTMODSEQ":
					st.HighestModSeq = n
				}
			}
		}
	}
	return st, nil
}

// UIDsFrom returns the UIDs >= from, in ascending order.
func (c *IMAP) UIDsFrom(from int64) ([]int64, error) {
	resps, err := c.cmd(fmt.Sprintf("UID SEARCH UID %d:*", from))
	if err != nil {
		return nil, err
	}
	var uids []int64
	for _, r := range resps {
		if r.kind != "SEARCH" {
			continue
		}
		for _, f := range r.fields {
			if n, err := strconv.ParseInt(asString(f), 10, 64); err == nil && n >= from {
				uids = append(uids, n)
			}
		}
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })
	return uids, nil
}

// MessageMeta is metadata fetched before downloading.
type MessageMeta struct {
	UID          int64
	Size         int64
	Flags        []string
	InternalDate *time.Time
}

// FetchMeta returns size, flags and internal date for uids.
func (c *IMAP) FetchMeta(uids []int64) (map[int64]*MessageMeta, error) {
	resps, err := c.cmd("UID FETCH " + uidSet(uids) + " (UID RFC822.SIZE FLAGS INTERNALDATE)")
	if err != nil {
		return nil, err
	}
	out := map[int64]*MessageMeta{}
	for _, r := range resps {
		if r.kind != "FETCH" || len(r.fields) == 0 {
			continue
		}
		kv, _ := r.fields[0].([]any)
		m := &MessageMeta{}
		for i := 0; i+1 < len(kv); i += 2 {
			switch strings.ToUpper(asString(kv[i])) {
			case "UID":
				m.UID, _ = strconv.ParseInt(asString(kv[i+1]), 10, 64)
			case "RFC822.SIZE":
				m.Size, _ = strconv.ParseInt(asString(kv[i+1]), 10, 64)
			case "FLAGS":
				if l, ok := kv[i+1].([]any); ok {
					for _, f := range l {
						m.Flags = append(m.Flags, asString(f))
					}
				}
			case "INTERNALDATE":
				if t, err := time.Parse("2-Jan-2006 15:04:05 -0700", strings.TrimSpace(asString(kv[i+1]))); err == nil {
					t = t.UTC()
					m.InternalDate = &t
				}
			}
		}
		if m.UID > 0 {
			out[m.UID] = m
		}
	}
	return out, nil
}

// FetchRaw downloads one message's exact bytes without marking it read.
func (c *IMAP) FetchRaw(uid int64) ([]byte, error) {
	resps, err := c.cmd(fmt.Sprintf("UID FETCH %d (UID BODY.PEEK[])", uid))
	if err != nil {
		return nil, err
	}
	for _, r := range resps {
		if r.kind != "FETCH" || len(r.fields) == 0 {
			continue
		}
		kv, _ := r.fields[0].([]any)
		var got int64
		var body []byte
		found := false
		for i := 0; i+1 < len(kv); i += 2 {
			k := strings.ToUpper(asString(kv[i]))
			switch {
			case k == "UID":
				got, _ = strconv.ParseInt(asString(kv[i+1]), 10, 64)
			case strings.HasPrefix(k, "BODY[") && strings.HasSuffix(k, "]"):
				found = true
				switch v := kv[i+1].(type) {
				case []byte:
					body = v
				case string:
					body = []byte(v)
				}
			}
		}
		if found && (got == uid || got == 0) {
			return body, nil
		}
	}
	return nil, fmt.Errorf("server returned no body for UID %d (it may have been deleted)", uid)
}

// FetchFlags returns the flags of every message in the open mailbox.
func (c *IMAP) FetchFlags() (map[int64][]string, error) {
	resps, err := c.cmd("UID FETCH 1:* (UID FLAGS)")
	if err != nil {
		return nil, err
	}
	out := map[int64][]string{}
	for _, r := range resps {
		if r.kind != "FETCH" || len(r.fields) == 0 {
			continue
		}
		kv, _ := r.fields[0].([]any)
		var uid int64
		flags := []string{}
		for i := 0; i+1 < len(kv); i += 2 {
			switch strings.ToUpper(asString(kv[i])) {
			case "UID":
				uid, _ = strconv.ParseInt(asString(kv[i+1]), 10, 64)
			case "FLAGS":
				if l, ok := kv[i+1].([]any); ok {
					for _, f := range l {
						flags = append(flags, asString(f))
					}
				}
			}
		}
		if uid > 0 {
			out[uid] = flags
		}
	}
	return out, nil
}

// StoreFlag adds or removes a flag on a message in the selected mailbox.
func (c *IMAP) StoreFlag(uid int64, add bool, flag string) error {
	op := "-FLAGS.SILENT"
	if add {
		op = "+FLAGS.SILENT"
	}
	_, err := c.cmd(fmt.Sprintf("UID STORE %d %s (%s)", uid, op, flag))
	return err
}

// Expunge permanently removes one message (marked \Deleted) from the
// selected mailbox. It needs UIDPLUS, so other clients' deleted messages are
// never removed by accident.
func (c *IMAP) Expunge(uid int64) error {
	if !c.caps["UIDPLUS"] {
		return ErrUnsupported
	}
	_, err := c.cmd(fmt.Sprintf("UID EXPUNGE %d", uid))
	return err
}

// Move moves a message from the selected mailbox to target and returns its
// new UID there when the server reports it (0 otherwise).
func (c *IMAP) Move(uid int64, target string) (int64, error) {
	switch {
	case c.caps["MOVE"]:
		resps, err := c.run([]any{fmt.Sprintf("UID MOVE %d ", uid), astring(target)}, nil)
		if err != nil {
			return 0, err
		}
		for _, r := range append(resps, c.tagged) {
			if n := codeUID(r, "COPYUID"); n > 0 {
				return n, nil
			}
		}
		return 0, nil
	case c.caps["UIDPLUS"]:
		if _, err := c.run([]any{fmt.Sprintf("UID COPY %d ", uid), astring(target)}, nil); err != nil {
			return 0, err
		}
		newUID := codeUID(c.tagged, "COPYUID")
		if err := c.StoreFlag(uid, true, `\Deleted`); err != nil {
			return newUID, err
		}
		return newUID, c.Expunge(uid)
	}
	return 0, fmt.Errorf("%w: moving needs the MOVE or UIDPLUS extension", ErrUnsupported)
}

// Create creates a mailbox (name already in modified UTF-7).
func (c *IMAP) Create(name string) error {
	_, err := c.run([]any{"CREATE ", astring(name)}, nil)
	if err == nil {
		c.run([]any{"SUBSCRIBE ", astring(name)}, nil) // best effort: other clients then show it too
	}
	return err
}

// Rename renames a mailbox; its subfolders move with it.
func (c *IMAP) Rename(from, to string) error {
	_, err := c.run([]any{"RENAME ", astring(from), " ", astring(to)}, nil)
	if err == nil {
		c.run([]any{"UNSUBSCRIBE ", astring(from)}, nil)
		c.run([]any{"SUBSCRIBE ", astring(to)}, nil)
	}
	return err
}

// Delete deletes a mailbox and the messages in it.
func (c *IMAP) Delete(name string) error {
	_, err := c.run([]any{"DELETE ", astring(name)}, nil)
	if err == nil {
		c.run([]any{"UNSUBSCRIBE ", astring(name)}, nil)
	}
	return err
}

// Append uploads a message to a mailbox and returns its UID when the server
// reports it (0 otherwise).
func (c *IMAP) Append(mailbox string, flags string, raw []byte) (int64, error) {
	if _, err := c.run([]any{"APPEND ", astring(mailbox), " (" + flags + ") ", literal(raw)}, nil); err != nil {
		return 0, err
	}
	return codeUID(c.tagged, "APPENDUID"), nil
}

// codeUID extracts the last UID from a COPYUID or APPENDUID response code.
func codeUID(r *imapResp, name string) int64 {
	if r == nil {
		return 0
	}
	f := strings.Fields(r.code)
	if len(f) < 3 || !strings.EqualFold(f[0], name) {
		return 0
	}
	n, _ := strconv.ParseInt(f[len(f)-1], 10, 64)
	return n
}

// uidSet formats UIDs as a compact sequence set, e.g. "1:3,7".
func uidSet(uids []int64) string {
	var sb strings.Builder
	for i := 0; i < len(uids); {
		j := i
		for j+1 < len(uids) && uids[j+1] == uids[j]+1 {
			j++
		}
		if sb.Len() > 0 {
			sb.WriteByte(',')
		}
		if j > i {
			fmt.Fprintf(&sb, "%d:%d", uids[i], uids[j])
		} else {
			fmt.Fprintf(&sb, "%d", uids[i])
		}
		i = j + 1
	}
	return sb.String()
}

// ---- command execution ----

// literal marks an argument sent as an IMAP literal.
type literal []byte

// astring encodes s as a quoted string, or as a literal if it is not 7-bit.
func astring(s string) any {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return literal(s)
		}
	}
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func (c *IMAP) cmd(command string) ([]*imapResp, error) { return c.run([]any{command}, nil) }

// run sends a command built from parts (strings and literals). onContinue
// supplies the reply to a "+" continuation request (for AUTHENTICATE).
func (c *IMAP) run(parts []any, onContinue func() []byte) ([]*imapResp, error) {
	c.tag++
	tag := "a" + strconv.Itoa(c.tag)
	var untagged []*imapResp
	w := bufio.NewWriter(c.conn)
	w.WriteString(tag + " ")
	for _, p := range parts {
		switch v := p.(type) {
		case string:
			w.WriteString(v)
		case literal:
			if c.caps["LITERAL+"] {
				fmt.Fprintf(w, "{%d+}\r\n", len(v))
			} else {
				fmt.Fprintf(w, "{%d}\r\n", len(v))
				if err := w.Flush(); err != nil {
					return nil, err
				}
				for { // wait for the continuation request
					r, err := c.read()
					if err != nil {
						return nil, err
					}
					if r.tag == "+" {
						break
					}
					if r.tag == tag {
						return nil, fmt.Errorf("%s %s", r.kind, r.text)
					}
					untagged = append(untagged, r)
				}
			}
			w.Write(v)
		}
	}
	w.WriteString("\r\n")
	if err := w.Flush(); err != nil {
		return nil, err
	}
	for {
		r, err := c.read()
		if err != nil {
			return nil, err
		}
		switch {
		case r.tag == "+":
			if onContinue == nil {
				return nil, errors.New("unexpected continuation request from server")
			}
			if _, err := c.conn.Write(onContinue()); err != nil {
				return nil, err
			}
		case r.tag == tag:
			c.tagged = r
			if r.kind != "OK" {
				return untagged, fmt.Errorf("server said %s: %s", r.kind, r.text)
			}
			return untagged, nil
		case r.tag == "*" && r.kind == "BYE":
			return untagged, fmt.Errorf("server closed the connection: %s", r.text)
		default:
			untagged = append(untagged, r)
		}
	}
}

// ---- response parsing ----

const maxLine = 1 << 20

// readLine reads one response line, reading any literals it announces. Each
// literal is replaced in the line by \x01<index>\x01.
func (c *IMAP) readLine() ([]byte, [][]byte, error) {
	var line []byte
	var lits [][]byte
	for {
		chunk, err := c.r.ReadSlice('\n')
		line = append(line, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(line) > maxLine {
				return nil, nil, errors.New("response line too long")
			}
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		body := bytes.TrimRight(line, "\r\n")
		if n, start, ok := literalSuffix(body); ok {
			limit := c.maxBytes + 1<<20
			if c.maxBytes <= 0 {
				limit = 512 << 20
			}
			if n > limit {
				return nil, nil, ErrTooLarge
			}
			lit := make([]byte, n)
			if _, err := io.ReadFull(c.r, lit); err != nil {
				return nil, nil, err
			}
			line = append(body[:start:start], fmt.Sprintf("\x01%d\x01", len(lits))...)
			lits = append(lits, lit)
			continue
		}
		return body, lits, nil
	}
}

// literalSuffix detects "{123}" or "{123+}" at the end of b.
func literalSuffix(b []byte) (n int64, start int, ok bool) {
	if len(b) < 3 || b[len(b)-1] != '}' {
		return 0, 0, false
	}
	open := bytes.LastIndexByte(b, '{')
	if open < 0 {
		return 0, 0, false
	}
	num := strings.TrimSuffix(string(b[open+1:len(b)-1]), "+")
	v, err := strconv.ParseInt(num, 10, 64)
	if err != nil || v < 0 {
		return 0, 0, false
	}
	return v, open, true
}

var statusKinds = map[string]bool{"OK": true, "NO": true, "BAD": true, "BYE": true, "PREAUTH": true}

func (c *IMAP) read() (*imapResp, error) {
	line, lits, err := c.readLine()
	if err != nil {
		return nil, err
	}
	r := &imapResp{}
	tag, rest, _ := strings.Cut(string(line), " ")
	r.tag = tag
	if tag == "+" {
		r.text = rest
		return r, nil
	}
	word, rest2, _ := strings.Cut(rest, " ")
	upper := strings.ToUpper(word)
	if statusKinds[upper] {
		r.kind = upper
		r.text = rest2
		if strings.HasPrefix(rest2, "[") {
			if end := strings.IndexByte(rest2, ']'); end > 0 {
				r.code = rest2[1:end]
				r.text = strings.TrimSpace(rest2[end+1:])
			}
		}
		return r, nil
	}
	if n, err := strconv.ParseInt(word, 10, 64); err == nil {
		r.num = n
		word, rest2, _ = strings.Cut(rest2, " ")
		upper = strings.ToUpper(word)
	}
	r.kind = upper
	t := &tokenizer{b: []byte(rest2), lits: lits}
	r.fields, err = t.values()
	if err != nil {
		return nil, fmt.Errorf("cannot parse %s response: %w", upper, err)
	}
	return r, nil
}

type tokenizer struct {
	b    []byte
	i    int
	lits [][]byte
}

func (t *tokenizer) values() ([]any, error) {
	var out []any
	for {
		t.skipSpace()
		if t.i >= len(t.b) || t.b[t.i] == ')' {
			return out, nil
		}
		v, err := t.value()
		if err != nil {
			return out, err
		}
		out = append(out, v)
	}
}

func (t *tokenizer) skipSpace() {
	for t.i < len(t.b) && t.b[t.i] == ' ' {
		t.i++
	}
}

func (t *tokenizer) value() (any, error) {
	switch c := t.b[t.i]; c {
	case '(':
		t.i++
		list, err := t.values()
		if err != nil {
			return nil, err
		}
		if t.i >= len(t.b) {
			return nil, errors.New("unclosed list")
		}
		t.i++ // ')'
		if list == nil {
			list = []any{}
		}
		return list, nil
	case '"':
		var sb strings.Builder
		t.i++
		for t.i < len(t.b) {
			ch := t.b[t.i]
			t.i++
			switch ch {
			case '\\':
				if t.i < len(t.b) {
					sb.WriteByte(t.b[t.i])
					t.i++
				}
			case '"':
				return sb.String(), nil
			default:
				sb.WriteByte(ch)
			}
		}
		return nil, errors.New("unterminated quoted string")
	case '\x01':
		end := bytes.IndexByte(t.b[t.i+1:], '\x01')
		if end < 0 {
			return nil, errors.New("bad literal marker")
		}
		idx, _ := strconv.Atoi(string(t.b[t.i+1 : t.i+1+end]))
		t.i += end + 2
		if idx < 0 || idx >= len(t.lits) {
			return nil, errors.New("bad literal index")
		}
		return t.lits[idx], nil
	default:
		start := t.i
		depth := 0
		for t.i < len(t.b) {
			ch := t.b[t.i]
			if ch == '[' {
				depth++
			} else if ch == ']' && depth > 0 {
				depth--
			} else if depth == 0 && (ch == ' ' || ch == '(' || ch == ')') {
				break
			}
			t.i++
		}
		if t.i == start {
			t.i++ // skip an unexpected character
			return string(t.b[start:t.i]), nil
		}
		atom := string(t.b[start:t.i])
		if strings.EqualFold(atom, "NIL") {
			return nil, nil
		}
		return atom, nil
	}
}

func asString(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case []byte:
		return string(s)
	}
	return ""
}

// Idle waits in the opened mailbox (IMAP IDLE, RFC 2177) until the server
// reports a change (new mail, a removed message or changed flags), ctx ends
// or maxWait passes, and then ends the IDLE. Servers drop connections idle
// for about half an hour, so maxWait should be shorter, and the connection's
// read timeout (Dialer.IdleTimeout) longer. It reports whether the server
// announced a change.
func (c *IMAP) Idle(ctx context.Context, maxWait time.Duration) (changed bool, err error) {
	if !c.caps["IDLE"] {
		return false, ErrUnsupported
	}
	c.tag++
	tag := "a" + strconv.Itoa(c.tag)
	if _, err := c.conn.Write([]byte(tag + " IDLE\r\n")); err != nil {
		return false, err
	}
	for { // the server's "+ idling"
		r, err := c.read()
		if err != nil {
			return false, err
		}
		if r.tag == "+" {
			break
		}
		if r.tag == tag {
			return false, fmt.Errorf("server said %s: %s", r.kind, r.text)
		}
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_, _ = c.conn.Write([]byte("DONE\r\n"))
			// The server has a few seconds to answer.
			_ = c.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		})
	}
	timer := time.AfterFunc(maxWait, stop)
	defer timer.Stop()
	defer context.AfterFunc(ctx, stop)()
	for {
		r, err := c.read()
		if err != nil {
			return changed, err
		}
		switch {
		case r.tag == tag:
			if r.kind != "OK" {
				return changed, fmt.Errorf("server said %s: %s", r.kind, r.text)
			}
			return changed, nil
		case r.tag == "*" && r.kind == "BYE":
			return changed, fmt.Errorf("server closed the connection: %s", r.text)
		case r.tag == "*" && (r.kind == "EXISTS" || r.kind == "EXPUNGE" || r.kind == "FETCH" || r.kind == "VANISHED"):
			changed = true
			stop() // the caller syncs; IDLE starts again afterwards
		}
	}
}
