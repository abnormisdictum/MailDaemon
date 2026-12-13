package mailclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"net/smtp"
	"path/filepath"
	"strings"
	"time"
)

// TestSMTP connects and signs in without sending anything.
func TestSMTP(ctx context.Context, d Dialer, ep Endpoint) error {
	c, err := smtpConnect(ctx, d, ep)
	if err != nil {
		return err
	}
	return c.Quit()
}

// Send delivers msg to the recipients through the account's SMTP server.
func Send(ctx context.Context, d Dialer, ep Endpoint, from string, rcpts []string, msg []byte) error {
	if err := noCRLF("sender", from); err != nil {
		return err
	}
	c, err := smtpConnect(ctx, d, ep)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := c.Mail(from); err != nil {
		return fmt.Errorf("server refused the sender %s: %w", from, err)
	}
	for _, r := range rcpts {
		if err := noCRLF("recipient", r); err != nil {
			return err
		}
		if err := c.Rcpt(r); err != nil {
			return fmt.Errorf("server refused the recipient %s: %w", r, err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("server refused the message: %w", err)
	}
	return c.Quit()
}

func smtpConnect(ctx context.Context, d Dialer, ep Endpoint) (*smtp.Client, error) {
	conn, err := d.dialSecurity(ctx, ep)
	if err != nil {
		return nil, err
	}
	c, err := smtp.NewClient(conn, ep.Host)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("no SMTP greeting: %w", err)
	}
	if err := c.Hello("maildaemon.localhost"); err != nil {
		c.Close()
		return nil, err
	}
	if ep.Security == SecuritySTARTTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			c.Close()
			return nil, errors.New("server does not offer STARTTLS; choose SSL/TLS or another port")
		}
		if err := c.StartTLS(tlsConfig(ep.Host)); err != nil {
			c.Close()
			return nil, fmt.Errorf("STARTTLS failed: %w", err)
		}
	}
	if ep.OAuthToken != "" {
		if ep.Security == SecurityNone {
			c.Close()
			return nil, errors.New("refusing to send a sign-in token over an unencrypted connection; choose SSL/TLS or STARTTLS")
		}
		if err := c.Auth(xoauth2Auth{ep.Username, ep.OAuthToken}); err != nil {
			c.Close()
			return nil, fmt.Errorf("sign-in failed: %w", err)
		}
		return c, nil
	}
	if ep.Username != "" {
		if ep.Security == SecurityNone {
			c.Close()
			return nil, errors.New("refusing to send a password over an unencrypted connection; choose SSL/TLS or STARTTLS")
		}
		ok, mechs := c.Extension("AUTH")
		if !ok {
			c.Close()
			return nil, errors.New("server does not accept sign-in (no AUTH); clear the username or check the port")
		}
		var auth smtp.Auth
		switch m := strings.ToUpper(mechs); {
		case strings.Contains(m, "PLAIN"):
			auth = smtp.PlainAuth("", ep.Username, ep.Password, ep.Host)
		case strings.Contains(m, "LOGIN"):
			auth = loginAuth{ep.Username, ep.Password}
		default:
			c.Close()
			return nil, fmt.Errorf("server offers no supported sign-in method (offers: %s)", mechs)
		}
		if err := c.Auth(auth); err != nil {
			c.Close()
			return nil, fmt.Errorf("sign-in failed: %w", err)
		}
	}
	return c, nil
}

// xoauth2Auth implements SASL XOAUTH2 for SMTP.
type xoauth2Auth struct{ user, token string }

func (a xoauth2Auth) Start(s *smtp.ServerInfo) (string, []byte, error) {
	if !s.TLS {
		return "", nil, errors.New("unencrypted connection")
	}
	return "XOAUTH2", xoauth2(a.user, a.token), nil
}

// Next answers an error challenge with an empty response, as XOAUTH2 requires.
func (a xoauth2Auth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return []byte{}, nil
	}
	return nil, nil
}

// loginAuth implements the widely used (non-standard) AUTH LOGIN mechanism.
type loginAuth struct{ user, pass string }

func (a loginAuth) Start(s *smtp.ServerInfo) (string, []byte, error) {
	if !s.TLS {
		return "", nil, errors.New("unencrypted connection")
	}
	return "LOGIN", nil, nil
}

func (a loginAuth) Next(from []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch strings.ToLower(strings.TrimSpace(string(from))) {
	case "username:", "user name", "username":
		return []byte(a.user), nil
	case "password:", "password":
		return []byte(a.pass), nil
	}
	return nil, fmt.Errorf("unexpected server challenge %q", from)
}

// ---- composing ----

// Attachment is a file to attach.
type Attachment struct {
	Filename    string
	ContentType string
	Data        []byte
}

// Draft is a message to build.
type Draft struct {
	From        mail.Address
	To, Cc, Bcc []mail.Address
	Subject     string
	Body        string
	InReplyTo   string
	References  string
	Attachments []Attachment
}

// Build renders d as an RFC 5322 message and returns the bytes and the
// envelope recipients (To, Cc and Bcc; Bcc is not written to the headers).
func Build(d Draft, now time.Time) ([]byte, []string, error) {
	if d.From.Address == "" {
		return nil, nil, errors.New("the sender address is missing")
	}
	if err := checkAddress("sender", d.From); err != nil {
		return nil, nil, err
	}
	var rcpts []string
	for _, list := range [][]mail.Address{d.To, d.Cc, d.Bcc} {
		for _, a := range list {
			if err := checkAddress("recipient", a); err != nil {
				return nil, nil, err
			}
			rcpts = append(rcpts, a.Address)
		}
	}
	if len(rcpts) == 0 {
		return nil, nil, errors.New("add at least one recipient")
	}
	oneLine := func(s string) string { return strings.Join(strings.Fields(s), " ") }

	var b bytes.Buffer
	hdr := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, v) }
	hdr("Date", now.Format(time.RFC1123Z))
	hdr("From", d.From.String())
	if len(d.To) > 0 {
		hdr("To", joinAddrs(d.To))
	}
	if len(d.Cc) > 0 {
		hdr("Cc", joinAddrs(d.Cc))
	}
	subject := oneLine(d.Subject)
	if len([]rune(subject)) > 900 {
		subject = string([]rune(subject)[:900])
	}
	hdr("Subject", mime.QEncoding.Encode("utf-8", subject))
	hdr("Message-ID", newMessageID(d.From.Address))
	if v := oneLine(d.InReplyTo); v != "" {
		hdr("In-Reply-To", v)
	}
	if v := oneLine(d.References); v != "" {
		hdr("References", v)
	}
	hdr("MIME-Version", "1.0")

	textPart := func(w *bytes.Buffer) {
		fmt.Fprintf(w, "Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
		qp := quotedprintable.NewWriter(w)
		qp.Write([]byte(strings.ReplaceAll(strings.ReplaceAll(d.Body, "\r\n", "\n"), "\n", "\r\n")))
		qp.Close()
		w.WriteString("\r\n")
	}
	if len(d.Attachments) == 0 {
		textPart(&b)
		return b.Bytes(), rcpts, nil
	}
	boundary := "md-" + randHex(12)
	fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=\"%s\"\r\n\r\n", boundary)
	fmt.Fprintf(&b, "--%s\r\n", boundary)
	textPart(&b)
	for _, a := range d.Attachments {
		name := filepath.Base(oneLine(a.Filename))
		if name == "" || name == "." || name == "/" {
			name = "attachment"
		}
		ct := a.ContentType
		if _, _, err := mime.ParseMediaType(ct); err != nil || ct == "" {
			ct = mime.TypeByExtension(filepath.Ext(name))
		}
		if ct == "" {
			ct = "application/octet-stream"
		}
		mt, _, _ := mime.ParseMediaType(ct)
		fmt.Fprintf(&b, "--%s\r\n", boundary)
		fmt.Fprintf(&b, "Content-Type: %s\r\n", mime.FormatMediaType(mt, map[string]string{"name": name}))
		fmt.Fprintf(&b, "Content-Disposition: %s\r\n", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
		enc := base64.StdEncoding.EncodeToString(a.Data)
		for len(enc) > 76 {
			b.WriteString(enc[:76] + "\r\n")
			enc = enc[76:]
		}
		b.WriteString(enc + "\r\n")
	}
	fmt.Fprintf(&b, "--%s--\r\n", boundary)
	return b.Bytes(), rcpts, nil
}

// checkAddress refuses an address or display name that holds a line break or
// NUL, which could start a new header or command.
func checkAddress(label string, a mail.Address) error {
	if err := noCRLF(label, a.Address); err != nil {
		return err
	}
	return noCRLF(label+" name", a.Name)
}

func joinAddrs(list []mail.Address) string {
	s := make([]string, len(list))
	for i, a := range list {
		s[i] = a.String()
	}
	return strings.Join(s, ", ")
}

func newMessageID(from string) string {
	domain := "maildaemon.localhost"
	if at := strings.LastIndexByte(from, '@'); at >= 0 && at < len(from)-1 {
		domain = from[at+1:]
	}
	return "<" + randHex(16) + "@" + domain + ">"
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
