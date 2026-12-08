package api

import (
	"context"
	"strings"
	"testing"

	"github.com/abnormisdictum/maildaemon/internal/mailparse"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

func TestViewAttachments(t *testing.T) {
	_, admin, tn, st, _ := setupOrg(t)
	var me struct{ User store.User }
	admin.expect(200, "GET", "/me", nil, &me)
	part := func(ctype, name, enc, body string) string {
		return "--b\r\nContent-Type: " + ctype + "\r\nContent-Disposition: attachment; filename=\"" + name + "\"\r\n" +
			"Content-Transfer-Encoding: " + enc + "\r\n\r\n" + body + "\r\n"
	}
	raw := "From: a@x.test\r\nSubject: Files\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain\r\n\r\nSee attached.\r\n" +
		part("image/png", "photo.png", "base64", "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==") +
		part("application/octet-stream", "invoice.pdf", "7bit", "%PDF-1.4\n%fake\n%%EOF") +
		part("text/csv", "data.csv", "7bit", "a,b\n1,<script>") +
		part("text/html", "page.html", "7bit", "<script>alert(1)</script>") +
		part("image/png", "fake.png", "7bit", "<html><script>alert(1)</script></html>") +
		part("image/svg+xml", "x.svg", "7bit", "<svg/>") + "--b--\r\n"
	var id string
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
		id, err = tx.StoreMessage(store.NewMessage{TenantID: tn.ID, UserID: me.User.ID, AccountID: a.ID, MailboxID: mb.ID}, mailparse.Parse([]byte(raw)))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Parts    []store.PartRow
		Viewable map[string]string
	}
	admin.expect(200, "GET", "/mail/messages/"+id, nil, &m)
	byName := map[string]string{}
	for _, p := range m.Parts {
		byName[p.Filename] = p.ID
	}
	want := map[string]string{"photo.png": "image", "invoice.pdf": "pdf", "data.csv": "text", "fake.png": "image", "page.html": "", "x.svg": ""}
	for name, kind := range want {
		if m.Viewable[byName[name]] != kind {
			t.Errorf("%s: viewable %q, want %q", name, m.Viewable[byName[name]], kind)
		}
	}

	check := func(name string, status int, ctype string) string {
		t.Helper()
		resp, body := admin.get("/api/v1/mail/parts/" + byName[name] + "/view")
		if resp.StatusCode != status {
			t.Fatalf("%s: status %d, want %d", name, resp.StatusCode, status)
		}
		if status != 200 {
			return body
		}
		h := resp.Header
		if h.Get("Content-Type") != ctype || h.Get("Cache-Control") != "no-store" ||
			!strings.HasPrefix(h.Get("Content-Disposition"), "inline") || h.Get("X-Frame-Options") != "SAMEORIGIN" {
			t.Fatalf("%s headers: %v", name, h)
		}
		return body
	}
	check("photo.png", 200, "image/png")
	check("invoice.pdf", 200, "application/pdf")
	if body := check("data.csv", 200, "text/plain; charset=utf-8"); !strings.Contains(body, "<script>") {
		t.Fatalf("csv body: %q", body) // shown as text, never as HTML
	}
	check("fake.png", 404, "") // HTML pretending to be an image
	check("page.html", 404, "")
	check("x.svg", 404, "")
}
