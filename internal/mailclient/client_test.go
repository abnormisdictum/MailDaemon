package mailclient

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/mail"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/mailparse"
)

var testDialer = Dialer{AllowLoopback: true, Timeout: 5 * time.Second, IdleTimeout: 5 * time.Second}

// serve starts a one-connection fake server running handle.
func serve(t *testing.T, handle func(r *bufio.Reader, w net.Conn)) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		handle(bufio.NewReader(c), c)
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

const testMsg = "Subject: Hello\r\nFrom: a@example.com\r\n\r\nLine one\r\n.dot line\r\n"

func TestIMAP(t *testing.T) {
	port := serve(t, func(r *bufio.Reader, w net.Conn) {
		fmt.Fprint(w, "* OK [CAPABILITY IMAP4rev1] ready\r\n")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			tag, cmd, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
			switch {
			case cmd == "CAPABILITY":
				fmt.Fprintf(w, "* CAPABILITY IMAP4rev1 LITERAL+\r\n%s OK done\r\n", tag)
			case strings.HasPrefix(cmd, "LOGIN "):
				if cmd != `LOGIN "user" "p\"ss"` {
					fmt.Fprintf(w, "%s NO [AUTHENTICATIONFAILED] bad %q\r\n", tag, cmd)
					continue
				}
				fmt.Fprintf(w, "%s OK logged in\r\n", tag)
			case cmd == `LIST "" "*"`:
				fmt.Fprint(w, "* LIST (\\HasNoChildren) \"/\" INBOX\r\n")
				fmt.Fprint(w, "* LIST (\\HasNoChildren \\Sent) \"/\" \"Sent Items\"\r\n")
				fmt.Fprint(w, "* LIST (\\Noselect) \"/\" {12}\r\nM&AOQ-rkt ok\r\n")
				fmt.Fprintf(w, "%s OK listed\r\n", tag)
			case strings.HasPrefix(cmd, "EXAMINE "):
				fmt.Fprint(w, "* 2 EXISTS\r\n* OK [UIDVALIDITY 42] valid\r\n* OK [UIDNEXT 12] next\r\n")
				fmt.Fprintf(w, "%s OK [READ-ONLY] done\r\n", tag)
			case cmd == "UID SEARCH UID 10:*":
				fmt.Fprintf(w, "* SEARCH 11 10\r\n%s OK done\r\n", tag)
			case strings.HasPrefix(cmd, "UID FETCH 10:11 "):
				fmt.Fprint(w, "* 1 FETCH (UID 10 RFC822.SIZE 100 FLAGS (\\Seen) INTERNALDATE \" 7-Dec-2026 10:00:00 +0100\")\r\n")
				fmt.Fprint(w, "* 2 FETCH (UID 11 RFC822.SIZE 200 FLAGS () INTERNALDATE \"07-Dec-2026 11:00:00 +0100\")\r\n")
				fmt.Fprintf(w, "%s OK done\r\n", tag)
			case cmd == "UID FETCH 10 (UID BODY.PEEK[])":
				fmt.Fprintf(w, "* 1 FETCH (UID 10 BODY[] {%d}\r\n%s)\r\n%s OK done\r\n", len(testMsg), testMsg, tag)
			case cmd == "LOGOUT":
				fmt.Fprintf(w, "* BYE bye\r\n%s OK done\r\n", tag)
				return
			default:
				fmt.Fprintf(w, "%s BAD unknown %q\r\n", tag, cmd)
			}
		}
	})

	ctx := context.Background()
	c, err := DialIMAP(ctx, testDialer, Endpoint{Host: "127.0.0.1", Port: port, Security: SecurityNone}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Login("user", `p"ss`); err != nil {
		t.Fatal(err)
	}
	boxes, err := c.List()
	if err != nil || len(boxes) != 3 {
		t.Fatalf("list: %v %+v", err, boxes)
	}
	if boxes[1].Name != "Sent Items" || boxes[1].Attributes[1] != `\Sent` || DecodeMailboxName(boxes[2].Name) != "Märkt ok" {
		t.Fatalf("mailboxes %+v", boxes)
	}
	st, err := c.Examine("INBOX")
	if err != nil || st.UIDValidity != 42 || st.UIDNext != 12 || st.Exists != 2 {
		t.Fatalf("examine %v %+v", err, st)
	}
	uids, err := c.UIDsFrom(10)
	if err != nil || len(uids) != 2 || uids[0] != 10 {
		t.Fatalf("uids %v %v", err, uids)
	}
	meta, err := c.FetchMeta(uids)
	if err != nil || meta[10].Size != 100 || meta[10].Flags[0] != `\Seen` || meta[10].InternalDate == nil || meta[11].InternalDate.Hour() != 10 {
		t.Fatalf("meta %v %+v", err, meta[10])
	}
	raw, err := c.FetchRaw(10)
	if err != nil || string(raw) != testMsg {
		t.Fatalf("raw %v %q", err, raw)
	}
}

func TestPOP3(t *testing.T) {
	port := serve(t, func(r *bufio.Reader, w net.Conn) {
		fmt.Fprint(w, "+OK ready\r\n")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.TrimRight(line, "\r\n")
			switch {
			case cmd == "USER u", cmd == "PASS p":
				fmt.Fprint(w, "+OK\r\n")
			case cmd == "UIDL":
				fmt.Fprint(w, "+OK\r\n1 abc\r\n2 def\r\n.\r\n")
			case cmd == "LIST 1":
				fmt.Fprint(w, "+OK 1 "+strconv.Itoa(len(testMsg))+"\r\n")
			case cmd == "RETR 1":
				stuffed := strings.ReplaceAll(testMsg, "\r\n.", "\r\n..")
				fmt.Fprint(w, "+OK\r\n"+stuffed+".\r\n")
			case cmd == "QUIT":
				fmt.Fprint(w, "+OK bye\r\n")
				return
			case strings.HasPrefix(cmd, "DELE"):
				panic("client must never delete")
			default:
				fmt.Fprint(w, "-ERR unknown\r\n")
			}
		}
	})
	c, err := DialPOP3(context.Background(), testDialer, Endpoint{Host: "127.0.0.1", Port: port, Security: SecurityNone})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Login("u", "p"); err != nil {
		t.Fatal(err)
	}
	list, err := c.UIDL()
	if err != nil || len(list) != 2 || list[1].UIDL != "def" {
		t.Fatalf("uidl %v %+v", err, list)
	}
	if n, err := c.Size(1); err != nil || n != int64(len(testMsg)) {
		t.Fatalf("size %v %d", err, n)
	}
	raw, err := c.Retr(1, 1<<20)
	if err != nil || string(raw) != testMsg {
		t.Fatalf("retr %v %q", err, raw)
	}
}

func TestSMTPSendAndBuild(t *testing.T) {
	got := make(chan string, 1)
	port := serve(t, func(r *bufio.Reader, w net.Conn) {
		fmt.Fprint(w, "220 test ESMTP\r\n")
		var data strings.Builder
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" {
					inData = false
					got <- data.String()
					fmt.Fprint(w, "250 queued\r\n")
					continue
				}
				data.WriteString(line)
				continue
			}
			switch cmd := strings.ToUpper(strings.TrimRight(line, "\r\n")); {
			case strings.HasPrefix(cmd, "EHLO"):
				fmt.Fprint(w, "250-test\r\n250 8BITMIME\r\n")
			case strings.HasPrefix(cmd, "MAIL FROM"), strings.HasPrefix(cmd, "RCPT TO"):
				fmt.Fprint(w, "250 ok\r\n")
			case cmd == "DATA":
				inData = true
				fmt.Fprint(w, "354 go\r\n")
			case cmd == "QUIT":
				fmt.Fprint(w, "221 bye\r\n")
				return
			default:
				fmt.Fprint(w, "500 what\r\n")
			}
		}
	})

	raw, rcpts, err := Build(Draft{
		From:        mail.Address{Name: "Björn", Address: "bjorn@example.se"},
		To:          []mail.Address{{Address: "anna@example.com"}},
		Bcc:         []mail.Address{{Address: "hidden@example.com"}},
		Subject:     "Hälsningar\r\nBcc: injected@example.com",
		Body:        "Hej!\n.leading dot\nÅÄÖ",
		Attachments: []Attachment{{Filename: "räkning.pdf", Data: []byte("%PDF-1.4\n")}},
	}, time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(rcpts) != 2 || strings.Contains(string(raw), "hidden@example.com") || strings.Contains(string(raw), "\r\nBcc:") {
		t.Fatalf("bcc leaked or header injected:\n%s", raw)
	}
	m := mailparse.Parse(raw)
	if m.Subject != "Hälsningar Bcc: injected@example.com" || !strings.Contains(m.TextBody, ".leading dot\r\nÅÄÖ") || !m.HasAttachments {
		t.Fatalf("round trip: subject %q text %q", m.Subject, m.TextBody)
	}
	if pdf := m.Root.Children[1]; pdf.Filename != "räkning.pdf" || string(pdf.Content) != "%PDF-1.4\n" {
		t.Fatalf("attachment %q %q", pdf.Filename, pdf.Content)
	}

	err = Send(context.Background(), testDialer, Endpoint{Host: "127.0.0.1", Port: port, Security: SecurityNone},
		"bjorn@example.se", rcpts, raw)
	if err != nil {
		t.Fatal(err)
	}
	if data := <-got; !strings.Contains(data, "\r\n..leading dot") {
		t.Fatalf("dot stuffing missing:\n%s", data)
	}
}

func TestPasswordRefusedWithoutTLS(t *testing.T) {
	port := serve(t, func(r *bufio.Reader, w net.Conn) {
		fmt.Fprint(w, "220 test\r\n")
		r.ReadString('\n')
		fmt.Fprint(w, "250-test\r\n250 AUTH PLAIN\r\n")
		r.ReadString('\n')
	})
	err := TestSMTP(context.Background(), testDialer, Endpoint{Host: "127.0.0.1", Port: port, Security: SecurityNone, Username: "u", Password: "p"})
	if err == nil || !strings.Contains(err.Error(), "unencrypted") {
		t.Fatalf("expected refusal, got %v", err)
	}
}

func TestDialerPolicy(t *testing.T) {
	d := Dialer{}
	for _, ip := range []string{"127.0.0.1", "169.254.169.254", "0.0.0.0", "::1", "192.168.1.10", "10.0.0.1"} {
		if d.checkIP(net.ParseIP(ip)) == nil {
			t.Errorf("%s must be refused by default", ip)
		}
	}
	if (Dialer{AllowPrivate: true}).checkIP(net.ParseIP("192.168.1.10")) != nil {
		t.Error("private address must be allowed when enabled")
	}
	if (Dialer{AllowPrivate: true}).checkIP(net.ParseIP("127.0.0.1")) == nil {
		t.Error("loopback must always be refused")
	}
	if d.checkIP(net.ParseIP("142.250.74.109")) != nil {
		t.Error("public address must be allowed")
	}
}

func TestXOAUTH2(t *testing.T) {
	want := base64.StdEncoding.EncodeToString([]byte("user=a@contoso.com\x01auth=Bearer good\x01\x01"))
	imapPort := func(accept bool) int {
		return serve(t, func(r *bufio.Reader, w net.Conn) {
			fmt.Fprint(w, "* OK ready\r\n")
			for {
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				tag, cmd, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
				switch cmd {
				case "CAPABILITY":
					fmt.Fprintf(w, "* CAPABILITY IMAP4rev1 AUTH=XOAUTH2\r\n%s OK\r\n", tag)
				case "AUTHENTICATE XOAUTH2":
					fmt.Fprint(w, "+ \r\n")
					resp, _ := r.ReadString('\n')
					if accept && strings.TrimSpace(resp) == want {
						fmt.Fprintf(w, "%s OK authenticated\r\n", tag)
						continue
					}
					fmt.Fprint(w, "+ eyJzdGF0dXMiOiI0MDEifQ==\r\n") // error report, client must answer with an empty line
					if empty, _ := r.ReadString('\n'); empty != "\r\n" {
						t.Errorf("client did not finish the failed exchange: %q", empty)
					}
					fmt.Fprintf(w, "%s NO AUTHENTICATE failed\r\n", tag)
				case "LOGOUT":
					fmt.Fprintf(w, "%s OK\r\n", tag)
					return
				}
			}
		})
	}
	for _, accept := range []bool{true, false} {
		c, err := DialIMAP(context.Background(), testDialer, Endpoint{Host: "127.0.0.1", Port: imapPort(accept), Security: SecurityNone}, 0)
		if err != nil {
			t.Fatal(err)
		}
		err = c.Authenticate(Endpoint{Username: "a@contoso.com", OAuthToken: "good"})
		if accept && err != nil || !accept && err == nil {
			t.Fatalf("IMAP accept=%v: %v", accept, err)
		}
		c.Close()
	}

	popPort := serve(t, func(r *bufio.Reader, w net.Conn) {
		fmt.Fprint(w, "+OK ready\r\n")
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			switch strings.TrimRight(line, "\r\n") {
			case "AUTH XOAUTH2":
				fmt.Fprint(w, "+ \r\n")
			case want:
				fmt.Fprint(w, "+OK signed in\r\n")
			case "QUIT":
				fmt.Fprint(w, "+OK\r\n")
				return
			default:
				fmt.Fprint(w, "-ERR\r\n")
			}
		}
	})
	p, err := DialPOP3(context.Background(), testDialer, Endpoint{Host: "127.0.0.1", Port: popPort, Security: SecurityNone})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if err := p.Authenticate(Endpoint{Username: "a@contoso.com", OAuthToken: "good"}); err != nil {
		t.Fatal(err)
	}
}

// TestCapabilitiesAfterSignIn: like Gmail, the server lists MOVE and UIDPLUS
// only after sign-in; the client must ask again and then move.
func TestCapabilitiesAfterSignIn(t *testing.T) {
	for _, method := range []string{"LOGIN", "AUTHENTICATE PLAIN", "AUTHENTICATE XOAUTH2"} {
		port := serve(t, func(r *bufio.Reader, w net.Conn) {
			fmt.Fprint(w, "* OK ready\r\n")
			signedIn := false
			for {
				line, err := r.ReadString('\n')
				if err != nil {
					return
				}
				tag, cmd, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
				switch {
				case cmd == "CAPABILITY" && !signedIn:
					extra := map[string]string{"LOGIN": "", "AUTHENTICATE PLAIN": " AUTH=PLAIN", "AUTHENTICATE XOAUTH2": " AUTH=XOAUTH2"}[method]
					fmt.Fprintf(w, "* CAPABILITY IMAP4rev1%s\r\n%s OK\r\n", extra, tag)
				case cmd == "CAPABILITY":
					fmt.Fprintf(w, "* CAPABILITY IMAP4rev1 MOVE UIDPLUS CONDSTORE\r\n%s OK\r\n", tag)
				case strings.HasPrefix(cmd, "LOGIN "):
					signedIn = true
					fmt.Fprintf(w, "%s OK logged in\r\n", tag)
				case strings.HasPrefix(cmd, "AUTHENTICATE "):
					fmt.Fprint(w, "+ \r\n")
					r.ReadString('\n')
					signedIn = true
					fmt.Fprintf(w, "%s OK authenticated\r\n", tag)
				case strings.HasPrefix(cmd, "UID MOVE 7 "):
					fmt.Fprintf(w, "* OK [COPYUID 1 7 42] moved\r\n%s OK done\r\n", tag)
				case cmd == "LOGOUT":
					fmt.Fprintf(w, "%s OK\r\n", tag)
					return
				default:
					fmt.Fprintf(w, "%s BAD unexpected %q\r\n", tag, cmd)
				}
			}
		})
		c, err := DialIMAP(context.Background(), testDialer, Endpoint{Host: "127.0.0.1", Port: port, Security: SecurityNone}, 0)
		if err != nil {
			t.Fatal(err)
		}
		if c.HasCap("MOVE") {
			t.Fatalf("%s: MOVE before sign-in", method)
		}
		ep := Endpoint{Username: "u", Password: "p"}
		if method == "AUTHENTICATE XOAUTH2" {
			ep.OAuthToken = "tok"
		}
		if err := c.Authenticate(ep); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		if !c.HasCap("MOVE") || !c.HasCap("UIDPLUS") || !c.HasCap("CONDSTORE") {
			t.Fatalf("%s: capabilities after sign-in not read", method)
		}
		uid, err := c.Move(7, "Archive")
		if err != nil || uid != 42 {
			t.Fatalf("%s: move: %d %v", method, uid, err)
		}
		c.Close()
	}
}

func TestBuildRefusesLineBreaksInAddresses(t *testing.T) {
	ok := mail.Address{Name: "Ann", Address: "ann@example.org"}
	for name, d := range map[string]Draft{
		"sender address": {From: mail.Address{Address: "a@example.org\r\nBcc: x@evil.test"}, To: []mail.Address{ok}},
		"sender name":    {From: mail.Address{Name: "A\r\nBcc: x@evil.test", Address: "a@example.org"}, To: []mail.Address{ok}},
		"recipient name": {From: ok, To: []mail.Address{{Name: "B\nBcc: x@evil.test", Address: "b@example.org"}}},
		"recipient NUL":  {From: ok, To: []mail.Address{{Address: "b@example.org\x00"}}},
	} {
		if _, _, err := Build(d, time.Now()); err == nil {
			t.Errorf("%s: Build accepted a line break", name)
		}
	}
	if _, _, err := Build(Draft{From: ok, To: []mail.Address{ok}, Subject: "Hi", Body: "x"}, time.Now()); err != nil {
		t.Errorf("a normal message was refused: %v", err)
	}
}
