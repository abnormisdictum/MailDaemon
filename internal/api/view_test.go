package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/abnormisdictum/maildaemon/internal/mailparse"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

func (c *client) get(path string) (*http.Response, string) {
	c.t.Helper()
	resp, err := c.hc.Get(c.srv.URL + path)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestHTMLView(t *testing.T) {
	var hits []string
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.URL.Path+" ua="+r.UserAgent()+" cookie="+r.Header.Get("Cookie")+" ref="+r.Referer())
		switch r.URL.Path {
		case "/logo.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte("\x89PNG\r\n\x1a\n fake"))
		case "/evil.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
		case "/s.css":
			w.Header().Set("Content-Type", "text/css")
			w.Write([]byte(`.x{background:url(bg.png)} </style><script>`))
		}
	}))
	defer remote.Close()

	_, admin, tn, st, _ := setupOrg(t)
	var me struct{ User store.User }
	admin.expect(200, "GET", "/me", nil, &me)
	raw := "From: Shop <news@shop.test>\r\nSubject: Sale\r\nMIME-Version: 1.0\r\nContent-Type: multipart/related; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/html; charset=utf-8\r\n\r\n" +
		`<html><head><link rel="stylesheet" href="` + remote.URL + `/s.css"><script>alert(1)</script></head>` +
		`<body><p onclick="x()">Hello</p><img src="` + remote.URL + `/logo.png"><img src="cid:pic@shop">` +
		`<img src="` + remote.URL + `/evil.svg"><img src="` + remote.URL + `/open.gif" width="1" height="1">` +
		`<a href="https://shop.test/x?utm_source=a&id=1">Buy</a></body></html>` + "\r\n" +
		"--b\r\nContent-Type: image/png\r\nContent-ID: <pic@shop>\r\nContent-Transfer-Encoding: base64\r\n\r\niVBORw0KGgo=\r\n--b--\r\n"
	var msgID string
	err := st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error {
		a := store.MailAccount{ID: store.NewID(), TenantID: tn.ID, UserID: me.User.ID, Name: "M", Email: "a@org.test",
			InProtocol: "imap", InHost: "h", InPort: 993, InSecurity: "tls", InUsername: "u", InPassword: "x",
			SMTPHost: "h", SMTPPort: 465, SMTPSecurity: "tls", SyncIntervalMinutes: 5}
		if err := tx.CreateMailAccount(&a); err != nil {
			return err
		}
		mb := store.Mailbox{AccountID: a.ID, RemoteName: "INBOX", Name: "INBOX", Role: "inbox", Attributes: []string{}}
		if err := tx.UpsertMailbox(tn.ID, me.User.ID, &mb); err != nil {
			return err
		}
		var err error
		msgID, err = tx.StoreMessage(store.NewMessage{TenantID: tn.ID, UserID: me.User.ID, AccountID: a.ID, MailboxID: mb.ID},
			mailparse.Parse([]byte(raw)))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	var m struct {
		View viewInfo
	}
	admin.expect(200, "GET", "/mail/messages/"+msgID, nil, &m)
	if m.View.Format != "html" || m.View.Remote != 3 || m.View.Trackers != 1 {
		t.Fatalf("view: %+v", m.View)
	}

	// Blocked: nothing remote, strict policy, frameable by MailDaemon only.
	resp, doc := admin.get("/api/v1/mail/messages/" + msgID + "/html")
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'none'") || !strings.Contains(csp, "sandbox") {
		t.Fatalf("CSP: %s", csp)
	}
	if resp.Header.Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("X-Frame-Options: %s", resp.Header.Get("X-Frame-Options"))
	}
	if strings.Contains(doc, remote.URL) || strings.Contains(doc, "<script") || strings.Contains(doc, "onclick") || !strings.Contains(doc, "/inline") {
		t.Fatalf("blocked document:\n%s", doc)
	}
	if len(hits) != 0 {
		t.Fatalf("remote server was contacted: %v", hits)
	}

	// The inline image is served for the view.
	cid := regexp.MustCompile(`/api/v1/mail/parts/[0-9a-f-]+/inline`).FindString(doc)
	if resp, _ := admin.get(cid); resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("inline part: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	// Allowed: remote content through the proxy, never directly.
	// The web reader sizes its frame to the message; the phone app's view
	// has a fixed height, so there the message scrolls itself.
	if !strings.Contains(doc, "overflow-y:hidden!important") {
		t.Fatal("the web reader's document must not scroll by itself")
	}
	if _, scrolling := admin.get("/api/v1/mail/messages/" + msgID + "/html?scroll=1&external=1"); !strings.Contains(scrolling, "overflow-y:auto!important") ||
		strings.Contains(scrolling, "overflow-y:hidden!important") {
		t.Fatal("the phone app's document must scroll")
	}
	_, doc = admin.get("/api/v1/mail/messages/" + msgID + "/html?external=1")
	if strings.Contains(doc, `src="`+remote.URL) || strings.Contains(doc, "open.gif") {
		t.Fatalf("allowed document loads directly or keeps the tracker:\n%s", doc)
	}
	proxied := regexp.MustCompile(`/api/v1/mail/proxy\?[^"]+`).FindAllString(doc, -1)
	if len(proxied) != 3 { // style sheet, logo, svg
		t.Fatalf("proxied: %v\n%s", proxied, doc)
	}
	byName := map[string]string{}
	for _, p := range proxied {
		p = strings.ReplaceAll(p, "&amp;", "&")
		u, _ := url.Parse(p)
		byName[u.Query().Get("u")[len(remote.URL):]] = p
	}
	resp, body := admin.get(byName["/logo.png"])
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" || !strings.HasPrefix(body, "\x89PNG") {
		t.Fatalf("proxied image: %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if resp, _ := admin.get(byName["/evil.svg"]); resp.StatusCode != 404 {
		t.Fatalf("SVG through the proxy: %d", resp.StatusCode)
	}
	resp, body = admin.get(byName["/s.css"])
	if resp.StatusCode != 200 || strings.Contains(body, "<") || !strings.Contains(body, "/api/v1/mail/proxy?") || !strings.Contains(body, "bg.png") {
		t.Fatalf("proxied style sheet: %d %q", resp.StatusCode, body)
	}
	for _, h := range hits {
		if !strings.Contains(h, "ua="+proxyUA) || !strings.HasSuffix(h, "cookie= ref=") {
			t.Fatalf("proxy leaked browser details: %s", h)
		}
	}

	// A tampered or foreign signature is refused.
	if resp, _ := admin.get(strings.Replace(byName["/logo.png"], "logo.png", "other.png", 1)); resp.StatusCode != 404 {
		t.Fatalf("tampered URL: %d", resp.StatusCode)
	}
	if resp, _ := newClient(t, admin.srv).get(byName["/logo.png"]); resp.StatusCode != 401 {
		t.Fatalf("signed-out proxy use: %d", resp.StatusCode)
	}
}
