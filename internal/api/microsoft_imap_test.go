package api

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/mailclient"
	"github.com/abnormisdictum/maildaemon/internal/oauth"
)

// outlookIMAP is a tiny IMAP server that, like Outlook, accepts an XOAUTH2
// token only together with the mailbox's own address.
func outlookIMAP(t *testing.T, mailbox string) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				fmt.Fprint(c, "* OK [CAPABILITY IMAP4rev1 AUTH=XOAUTH2 SASL-IR] ready\r\n")
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
					switch {
					case strings.HasPrefix(cmd, "AUTHENTICATE XOAUTH2"):
						fmt.Fprint(c, "+ \r\n")
						resp, _ := r.ReadString('\n')
						raw, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(resp))
						if strings.HasPrefix(string(raw), "user="+mailbox+"\x01") {
							fmt.Fprintf(c, "%s OK AUTHENTICATE completed.\r\n", tag)
						} else {
							fmt.Fprintf(c, "%s NO AUTHENTICATE failed.\r\n", tag)
						}
					case cmd == "CAPABILITY":
						fmt.Fprintf(c, "* CAPABILITY IMAP4rev1 AUTH=XOAUTH2\r\n%s OK done\r\n", tag)
					case strings.HasPrefix(cmd, "LIST"):
						fmt.Fprintf(c, "* LIST (\\HasNoChildren) \"/\" INBOX\r\n%s OK done\r\n", tag)
					case cmd == "LOGOUT":
						fmt.Fprintf(c, "* BYE\r\n%s OK bye\r\n", tag)
						return
					default:
						fmt.Fprintf(c, "%s OK\r\n", tag)
					}
				}
			}(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// A Microsoft account's IMAP username is found among the addresses its
// sign-in gave, and a refusal explains its likely causes.
func TestMicrosoftIncoming(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	d := mailclient.Dialer{AllowPrivate: true, AllowLoopback: true}
	port := outlookIMAP(t, "pat@outlook.com")
	ep := mailclient.Endpoint{Host: "127.0.0.1", Port: port, Security: "none", Username: "pat@gmail.example", OAuthToken: "tok"}

	tok := &oauth.Token{Names: []string{"pat@gmail.example", "pat@outlook.com"}, Personal: true}
	user, res := microsoftIncoming(ctx, d, ep, "imap", 1<<20, tok)
	if !res.OK || user != "pat@outlook.com" {
		t.Fatalf("second address not used: %q %+v", user, res)
	}

	tok = &oauth.Token{Names: []string{"pat@gmail.example"}, Personal: true}
	user, res = microsoftIncoming(ctx, d, ep, "imap", 1<<20, tok)
	if res.OK || user != "pat@gmail.example" || !strings.HasPrefix(res.Detail, "Outlook refused the sign-in for pat@gmail.example") ||
		!strings.Contains(res.Detail, "Let devices and apps use IMAP") || !strings.Contains(res.Detail, "private window") {
		t.Fatalf("refusal: %q %+v", user, res)
	}
}
