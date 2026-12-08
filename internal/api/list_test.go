package api

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/abnormisdictum/maildaemon/internal/mailparse"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

type listPage struct {
	Messages []store.MessageSummary
	Next     string
	Total    *int
}

func TestListSortFilterAndBulk(t *testing.T) {
	_, admin, tn, st, _ := setupOrg(t)
	var me struct{ User store.User }
	admin.expect(200, "GET", "/me", nil, &me)
	var inbox, archive store.Mailbox
	err := st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error {
		a := store.MailAccount{ID: store.NewID(), TenantID: tn.ID, UserID: me.User.ID, Name: "M", Email: "a@org.test",
			InProtocol: "imap", InHost: "h", InPort: 993, InSecurity: "tls", InUsername: "u", InPassword: "x",
			SMTPHost: "h", SMTPPort: 465, SMTPSecurity: "tls", SyncIntervalMinutes: 5}
		if err := tx.CreateMailAccount(&a); err != nil {
			return err
		}
		inbox = store.Mailbox{AccountID: a.ID, RemoteName: "INBOX", Name: "INBOX", Role: "inbox", Attributes: []string{}}
		archive = store.Mailbox{AccountID: a.ID, RemoteName: "Archive", Name: "Archive", Role: "archive", Attributes: []string{}}
		for _, mb := range []*store.Mailbox{&inbox, &archive} {
			if err := tx.UpsertMailbox(tn.ID, me.User.ID, mb); err != nil {
				return err
			}
		}
		senders := []string{"Cecilia", "anna", "Bertil", "david", "Erik", "fia", "Gustav"}
		for i, name := range senders {
			uid := int64(i + 1)
			att := ""
			if i%3 == 0 {
				att = "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nhi\r\n--b\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=a.pdf\r\n\r\n%PDF-1\r\n--b--\r\n"
			} else {
				att = "\r\nBody " + strings.Repeat("x", i*100) + "\r\n"
			}
			raw := fmt.Sprintf("From: %s <%s@x.test>\r\nSubject: Subject %c\r\nDate: Mon, %d Dec 2026 10:00:00 +0000\r\nMIME-Version: 1.0\r\n%s",
				name, strings.ToLower(name), 'z'-i, i+1, att)
			if _, err := tx.StoreMessage(store.NewMessage{TenantID: tn.ID, UserID: me.User.ID, AccountID: a.ID, MailboxID: inbox.ID,
				RemoteUID: &uid, Seen: i%2 == 0}, mailparse.Parse([]byte(raw))); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// all pages for a query, following cursors with a page size of 3
	all := func(query string) ([]store.MessageSummary, int) {
		t.Helper()
		var out []store.MessageSummary
		total := -1
		next := ""
		for i := 0; i < 10; i++ {
			var p listPage
			q := "/mail/messages?limit=3&" + query
			if next != "" {
				q += "&after=" + url.QueryEscape(next)
			}
			admin.expect(200, "GET", q, nil, &p)
			if p.Total != nil {
				total = *p.Total
			}
			out = append(out, p.Messages...)
			if next = p.Next; next == "" {
				break
			}
		}
		return out, total
	}
	names := func(list []store.MessageSummary) string {
		var b []string
		for _, m := range list {
			b = append(b, m.FromName)
		}
		return strings.Join(b, ",")
	}

	cases := map[string]string{
		"":                                  "Gustav,fia,Erik,david,Bertil,anna,Cecilia", // newest first
		"sort=date&order=asc":               "Cecilia,anna,Bertil,david,Erik,fia,Gustav",
		"sort=from&order=asc":               "anna,Bertil,Cecilia,david,Erik,fia,Gustav", // case-insensitive
		"sort=from":                         "Gustav,fia,Erik,david,Cecilia,Bertil,anna",
		"sort=subject&order=asc":            "Gustav,fia,Erik,david,Bertil,anna,Cecilia", // Subject t..z
		"unread=1":                          "fia,david,anna",
		"unread=0&sort=from&order=asc":      "Bertil,Cecilia,Erik,Gustav",
		"attachments=1":                     "Gustav,david,Cecilia",
		"from=ANNA":                         "anna",
		"since=2026-12-03&until=2026-12-05": "Erik,david,Bertil",
		"q=Subject%20w":                     "david",
	}
	for q, want := range cases {
		list, total := all(q)
		if got := names(list); got != want || total != len(list) {
			t.Errorf("%q: got %s (total %d), want %s", q, got, total, want)
		}
	}
	// Size sort works and pages without repeats.
	if list, _ := all("sort=size&order=asc"); len(list) != 7 || list[0].Size > list[6].Size {
		t.Errorf("size sort: %v", names(list))
	}
	admin.expect(400, "GET", "/mail/messages?sort=evil", nil, nil)
	admin.expect(400, "GET", "/mail/messages?after=bm90LWEtY3Vyc29y", nil, nil)
	admin.expect(400, "GET", "/mail/messages?since=yesterday", nil, nil)

	// Bulk: mark the unread ones read by filter, then move some by id.
	var res struct {
		Done   int
		Failed []bulkFailure
	}
	admin.expect(200, "POST", "/mail/messages/bulk", map[string]any{"action": "seen", "filter": map[string]string{"unread": "1"}}, &res)
	if res.Done != 3 || len(res.Failed) != 0 {
		t.Fatalf("bulk seen: %+v", res)
	}
	if list, _ := all("unread=1"); len(list) != 0 {
		t.Fatalf("still unread: %s", names(list))
	}
	list, _ := all("")
	ids := []string{list[0].ID, list[1].ID, "00000000-0000-0000-0000-000000000000"}
	admin.expect(200, "POST", "/mail/messages/bulk", map[string]any{"action": "move", "ids": ids, "mailbox_id": archive.ID}, &res)
	if res.Done != 2 || len(res.Failed) != 1 {
		t.Fatalf("bulk move: %+v", res)
	}
	if moved, _ := all("mailbox=" + archive.ID); names(moved) != "Gustav,fia" {
		t.Fatalf("archive: %s", names(moved))
	}
	// Moving into the folder they are already in fails per message.
	admin.expect(200, "POST", "/mail/messages/bulk", map[string]any{"action": "move", "ids": ids[:2], "mailbox_id": archive.ID}, &res)
	if res.Done != 0 || len(res.Failed) != 2 || !strings.Contains(res.Failed[0].Reason, "already") {
		t.Fatalf("bulk move again: %+v", res)
	}
	admin.expect(200, "POST", "/mail/messages/bulk", map[string]any{"action": "delete", "from": "maildaemon",
		"filter": map[string]string{"mailbox": archive.ID}}, &res)
	if res.Done != 2 {
		t.Fatalf("bulk delete: %+v", res)
	}
	if left, total := all(""); total != 5 {
		t.Fatalf("after delete: %d %s", total, names(left))
	}
	admin.expect(400, "POST", "/mail/messages/bulk", map[string]any{"action": "explode", "ids": ids}, nil)
	admin.expect(400, "POST", "/mail/messages/bulk", map[string]any{"action": "delete", "ids": ids}, nil) // no "from"
}
