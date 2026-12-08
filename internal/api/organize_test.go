package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/actions"
	"github.com/abnormisdictum/maildaemon/internal/mailparse"
	"github.com/abnormisdictum/maildaemon/internal/rules"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// orgMail sets up an organization admin with two IMAP accounts:
// Work (INBOX, Bills, Archive) and Home (INBOX), and some messages.
type orgMail struct {
	platform, user        *client
	st                    *store.Store
	tn                    store.Tenant
	me                    store.User
	work, home            store.MailAccount
	inbox, bills, archive store.Mailbox
	homeInbox             store.Mailbox
	ids                   map[string]string // subject -> id
}

func setupOrgMail(t *testing.T) *orgMail {
	platform, admin, tn, st, _ := setupOrg(t)
	o := &orgMail{platform: platform, user: admin, st: st, tn: tn, ids: map[string]string{}}
	var me struct{ User store.User }
	admin.expect(200, "GET", "/me", nil, &me)
	o.me = me.User
	err := st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error {
		acct := func(name string) store.MailAccount {
			return store.MailAccount{ID: store.NewID(), TenantID: tn.ID, UserID: o.me.ID, Name: name, Email: name + "@x.test",
				InProtocol: "imap", InHost: "h", InPort: 993, InSecurity: "tls", InUsername: "u", InPassword: "x",
				SMTPHost: "h", SMTPPort: 465, SMTPSecurity: "tls", SyncIntervalMinutes: 5}
		}
		o.work, o.home = acct("Work"), acct("Home")
		for _, a := range []*store.MailAccount{&o.work, &o.home} {
			if err := tx.CreateMailAccount(a); err != nil {
				return err
			}
		}
		o.inbox = store.Mailbox{AccountID: o.work.ID, RemoteName: "INBOX", Name: "INBOX", Role: "inbox", Attributes: []string{}}
		o.bills = store.Mailbox{AccountID: o.work.ID, RemoteName: "Bills", Name: "Bills", Attributes: []string{}}
		o.archive = store.Mailbox{AccountID: o.work.ID, RemoteName: "Archive", Name: "Archive", Role: "archive", Attributes: []string{}}
		o.homeInbox = store.Mailbox{AccountID: o.home.ID, RemoteName: "INBOX", Name: "INBOX", Role: "inbox", Attributes: []string{}}
		for _, mb := range []*store.Mailbox{&o.inbox, &o.bills, &o.archive, &o.homeInbox} {
			if err := tx.UpsertMailbox(tn.ID, o.me.ID, mb); err != nil {
				return err
			}
		}
		msgs := []struct {
			box              *store.Mailbox
			from, subj, body string
		}{
			{&o.inbox, "billing@shop.example", "Invoice 1", "Pay 100 SEK"},
			{&o.inbox, "billing@shop.example", "Invoice 2", "Pay 200 SEK"},
			{&o.inbox, "news@letters.example", "Weekly news", "Our offers"},
			{&o.archive, "anna@x.example", "Old trip", "The trip to Rome"},
			{&o.homeInbox, "mum@family.example", "Dinner", "Dinner on Sunday?"},
		}
		for i, m := range msgs {
			uid := int64(i + 1)
			raw := fmt.Sprintf("From: %s\r\nTo: pat@x.test\r\nSubject: %s\r\nDate: Mon, %d Dec 2020 10:00:00 +0000\r\n\r\n%s\r\n", m.from, m.subj, i+1, m.body)
			id, err := tx.StoreMessage(store.NewMessage{TenantID: tn.ID, UserID: o.me.ID, AccountID: m.box.AccountID,
				MailboxID: m.box.ID, RemoteUID: &uid}, mailparse.Parse([]byte(raw)))
			if err != nil {
				return err
			}
			o.ids[m.subj] = id
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func subjects(list []store.MessageSummary) string {
	var s []string
	for _, m := range list {
		s = append(s, m.Subject)
	}
	return strings.Join(s, ",")
}

func TestStarsImportanceTags(t *testing.T) {
	o := setupOrgMail(t)
	c := o.user
	id := o.ids["Invoice 1"]
	c.expect(204, "PATCH", "/mail/messages/"+id, map[string]any{"starred": true, "importance": 1, "add_tags": []string{" Bills ", "shop"}}, nil)
	c.expect(204, "PATCH", "/mail/messages/"+o.ids["Invoice 2"], map[string]any{"add_tags": []string{"bills"}}, nil)
	c.expect(400, "PATCH", "/mail/messages/"+id, map[string]any{"importance": 3}, nil)
	c.expect(400, "PATCH", "/mail/messages/"+id, map[string]any{"add_tags": []string{"<b>"}}, nil)

	var m struct{ store.MessageSummary }
	c.expect(200, "GET", "/mail/messages/"+id, nil, &m)
	if !m.Starred || m.Importance != 1 || strings.Join(m.Tags, ",") != "bills,shop" {
		t.Fatalf("message: %+v", m.MessageSummary)
	}
	var page listPage
	c.expect(200, "GET", "/mail/messages?starred=1", nil, &page)
	if subjects(page.Messages) != "Invoice 1" {
		t.Fatalf("starred: %s", subjects(page.Messages))
	}
	c.expect(200, "GET", "/mail/messages?tag=bills&sort=date&order=asc", nil, &page)
	if subjects(page.Messages) != "Invoice 1,Invoice 2" {
		t.Fatalf("tag: %s", subjects(page.Messages))
	}
	c.expect(200, "GET", "/mail/messages?importance=1", nil, &page)
	if len(page.Messages) != 1 {
		t.Fatalf("importance: %s", subjects(page.Messages))
	}
	var tags []store.TagCount
	c.expect(200, "GET", "/mail/tags", nil, &tags)
	if len(tags) != 2 || tags[0].Tag != "bills" || tags[0].Count != 2 {
		t.Fatalf("tags: %+v", tags)
	}
	// Removing a tag; star write-back queued for the IMAP account.
	c.expect(204, "PATCH", "/mail/messages/"+id, map[string]any{"remove_tags": []string{"shop"}, "starred": false}, nil)
	var ops int
	o.st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error {
		list, err := tx.DueOps(o.work.ID)
		ops = len(list)
		return err
	})
	if ops != 1 { // star then unstar: the later change replaced the earlier one
		t.Fatalf("queued ops: %d", ops)
	}
	// Bulk tag with the new action form.
	var res bulkResult
	c.expect(200, "POST", "/mail/messages/bulk", map[string]any{"type": "tag", "tags": []string{"triage"},
		"filter": map[string]string{"mailbox": o.inbox.ID}}, &res)
	if res.Done != 3 {
		t.Fatalf("bulk tag: %+v", res)
	}
}

func TestRules(t *testing.T) {
	o := setupOrgMail(t)
	c := o.user
	billsRule := map[string]any{"name": "Bills", "conditions": []map[string]string{{"field": "from", "op": "contains", "value": "billing@"}},
		"actions": []map[string]any{{"type": "move", "mailbox_id": o.bills.ID}, {"type": "tag", "tags": []string{"bills"}}}}

	// Moving into another account's folder is refused when the rule is for one account.
	bad := map[string]any{"name": "x", "account_id": o.home.ID, "conditions": billsRule["conditions"], "actions": billsRule["actions"]}
	c.expect(400, "POST", "/mail/rules", bad, nil)

	var pv rulePreview
	c.expect(200, "POST", "/mail/rules/preview", billsRule, &pv)
	if pv.Matched != 2 || len(pv.Examples) != 2 || !strings.Contains(pv.Description, "move to “Work / Bills”") {
		t.Fatalf("preview: %+v", pv)
	}
	var saved store.Rule
	c.expect(201, "POST", "/mail/rules", billsRule, &saved)
	var list []ruleView
	c.expect(200, "GET", "/mail/rules", nil, &list)
	if len(list) != 1 || list[0].Description == "" || list[0].CreatedBy != "user" {
		t.Fatalf("rules: %+v", list)
	}
	var out rules.Outcome
	c.expect(200, "POST", "/mail/rules/"+saved.ID+"/run", nil, &out)
	if out.Matched != 2 || out.Changed != 2 {
		t.Fatalf("run: %+v", out)
	}
	var page listPage
	c.expect(200, "GET", "/mail/messages?mailbox="+o.bills.ID, nil, &page)
	if len(page.Messages) != 2 || strings.Join(page.Messages[0].Tags, ",") != "bills" {
		t.Fatalf("bills folder: %+v", page.Messages)
	}

	// New mail: the engine applies enabled rules to inbox mail dated after the rule.
	var fresh, old string
	err := o.st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error {
		for i, date := range []string{"Mon, 1 Dec 2031 10:00:00 +0000", "Mon, 1 Dec 2001 10:00:00 +0000"} {
			uid := int64(100 + i)
			id, err := tx.StoreMessage(store.NewMessage{TenantID: o.tn.ID, UserID: o.me.ID, AccountID: o.work.ID,
				MailboxID: o.inbox.ID, RemoteUID: &uid},
				mailparse.Parse([]byte("From: billing@shop.example\r\nSubject: New bill\r\nDate: "+date+"\r\n\r\nx\r\n")))
			if err != nil {
				return err
			}
			if i == 0 {
				fresh = id
			} else {
				old = id
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	engine := &rules.Engine{Store: o.st, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	engine.Process(context.Background(), actions.Actor{TenantID: o.tn.ID, UserID: o.me.ID}, []string{fresh, old})
	var m1, m2 struct{ store.MessageSummary }
	c.expect(200, "GET", "/mail/messages/"+fresh, nil, &m1)
	c.expect(200, "GET", "/mail/messages/"+old, nil, &m2)
	if m1.MailboxID != o.bills.ID || m2.MailboxID != o.inbox.ID {
		t.Fatalf("engine: fresh in %s, old in %s (bills %s)", m1.MailboxID, m2.MailboxID, o.bills.ID)
	}

	// Disable, reorder, delete.
	billsRule["enabled"] = false
	c.expect(200, "PUT", "/mail/rules/"+saved.ID, billsRule, &saved)
	if saved.Enabled {
		t.Fatal("still enabled")
	}
	c.expect(204, "POST", "/mail/rules/order", map[string]any{"ids": []string{saved.ID}}, nil)
	c.expect(204, "DELETE", "/mail/rules/"+saved.ID, nil, nil)
	c.expect(404, "DELETE", "/mail/rules/"+saved.ID, nil, nil)
}

// fakeLLM answers chat requests with the next canned answer.
type fakeLLM struct {
	mu      sync.Mutex
	answers []string
	prompts []string
}

func (f *fakeLLM) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		answer := "Nothing to say."
		if len(f.answers) > 0 {
			answer, f.answers = f.answers[0], f.answers[1:]
		}
		all := ""
		for _, m := range req.Messages {
			all += m.Content + "\n"
		}
		f.prompts = append(f.prompts, all)
		f.mu.Unlock()
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"role": "assistant", "content": answer}}}})
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (f *fakeLLM) lastPrompt() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.prompts[len(f.prompts)-1]
}

func TestAIScopeAndProposals(t *testing.T) {
	o := setupOrgMail(t)
	c := o.user
	llm := &fakeLLM{}
	o.platform.expect(200, "PUT", "/platform/settings", map[string]any{"ai.localai_url": llm.serve(t), "ai.chat_model": "m"}, nil)
	c.expect(200, "PUT", "/admin/settings", map[string]any{"ai.enabled": true}, nil)

	var status struct {
		Permissions map[string]bool
	}
	c.expect(200, "GET", "/ai/status", nil, &status)
	if !status.Permissions["actions"] || status.Permissions["delete"] || !status.Permissions["rules"] {
		t.Fatalf("default permissions: %v", status.Permissions)
	}

	// AI access limited to the Home account.
	c.expect(200, "PUT", "/me/prefs", map[string]any{"ai_auto_tag": false, "ai_scope": map[string]any{"accounts": []string{o.home.ID}, "mailboxes": []string{}}}, nil)
	var ans struct {
		Answer   string
		Sources  []store.AIDoc
		Proposal *proposalView
	}
	c.expect(200, "POST", "/ai/ask", map[string]string{"question": "invoice dinner news trip"}, &ans)
	if len(ans.Sources) != 1 || ans.Sources[0].Subject != "Dinner" {
		t.Fatalf("sources outside the scope: %+v", ans.Sources)
	}
	if strings.Contains(llm.lastPrompt(), "Invoice") {
		t.Fatal("mail outside the scope reached the model")
	}
	c.expect(403, "POST", "/ai/summarize", map[string]string{"message_id": o.ids["Invoice 1"]}, nil)
	c.expect(403, "POST", "/ai/ask", map[string]string{"question": "x", "account_id": o.work.ID}, nil)
	c.expect(400, "PUT", "/me/prefs", map[string]any{"ai_scope": map[string]any{"accounts": []string{"00000000-0000-0000-0000-000000000000"}}}, nil)

	// Back to all mail; the assistant proposes tagging the bills.
	c.expect(200, "PUT", "/me/prefs", map[string]any{"ai_scope": map[string]any{}}, nil)
	llm.answers = []string{"I will tag the two invoices.\n```json\n" +
		`{"proposal": "once", "name": "Tag bills", "match_all": true, "conditions": [{"field": "subject", "op": "starts_with", "value": "invoice"}], "actions": [{"type": "tag", "tags": ["bills"]}, {"type": "star"}]}` +
		"\n```"}
	c.expect(200, "POST", "/ai/ask", map[string]string{"question": "Tag my invoices as bills and star them"}, &ans)
	if ans.Proposal == nil || ans.Proposal.ID == "" || ans.Proposal.Matched != 2 || strings.Contains(ans.Answer, "```") {
		t.Fatalf("proposal: %+v answer %q", ans.Proposal, ans.Answer)
	}
	if !strings.Contains(llm.lastPrompt(), o.bills.ID+": Work / Bills") {
		t.Fatal("the model was not told the folders")
	}
	// Nothing changed before confirming.
	var page listPage
	c.expect(200, "GET", "/mail/messages?tag=bills", nil, &page)
	if len(page.Messages) != 0 {
		t.Fatal("changed before confirmation")
	}
	var exec struct{ Outcome rules.Outcome }
	c.expect(200, "POST", "/ai/proposals/"+ans.Proposal.ID, nil, &exec)
	if exec.Outcome.Changed != 2 {
		t.Fatalf("execute: %+v", exec)
	}
	c.expect(200, "GET", "/mail/messages?tag=bills&starred=1", nil, &page)
	if len(page.Messages) != 2 {
		t.Fatalf("after execute: %s", subjects(page.Messages))
	}
	c.expect(410, "POST", "/ai/proposals/"+ans.Proposal.ID, nil, nil) // used up

	// Deleting is off by default: the proposal comes back with the reason.
	llm.answers = []string{"Deleting the newsletter.\n```json\n" +
		`{"proposal": "once", "conditions": [{"field": "from", "op": "contains", "value": "news@"}], "actions": [{"type": "delete", "from_server": true}]}` + "\n```"}
	ans.Proposal = nil
	c.expect(200, "POST", "/ai/ask", map[string]string{"question": "Delete the newsletters"}, &ans)
	if ans.Proposal == nil || ans.Proposal.ID != "" || !strings.Contains(ans.Proposal.Error, "delete") {
		t.Fatalf("delete proposal: %+v", ans.Proposal)
	}
	if strings.Contains(llm.lastPrompt(), "delete (") {
		t.Fatal("the model was offered deletion")
	}

	// A rule proposal; then the organization forbids rules before it is confirmed.
	llm.answers = []string{"A rule for family mail.\n```json\n" +
		`{"proposal": "rule", "name": "Family", "conditions": [{"field": "from", "op": "ends_with", "value": "@family.example"}], "actions": [{"type": "importance", "importance": 1}], "apply_to_existing": true}` + "\n```"}
	ans.Proposal = nil
	c.expect(200, "POST", "/ai/ask", map[string]string{"question": "Always mark family mail important"}, &ans)
	if ans.Proposal == nil || ans.Proposal.ID == "" || ans.Proposal.Kind != "rule" || ans.Proposal.Matched != 1 {
		t.Fatalf("rule proposal: %+v", ans.Proposal)
	}
	c.expect(200, "PUT", "/admin/settings", map[string]any{"ai.allow_rules": false}, nil)
	c.expect(403, "POST", "/ai/proposals/"+ans.Proposal.ID, nil, nil)
	c.expect(200, "PUT", "/admin/settings", map[string]any{"ai.allow_rules": true}, nil)
	ans.Proposal = nil
	c.expect(200, "POST", "/ai/ask", map[string]string{"question": "Always mark family mail important"}, &ans) // answers ran out: no proposal
	if ans.Proposal != nil {
		t.Fatalf("plain answer produced a proposal: %+v", ans.Proposal)
	}

	// With every AI permission off, the model is not offered changes.
	o.platform.expect(200, "PUT", "/platform/settings", map[string]any{"ai.allow_actions": false, "ai.allow_rules": false}, nil)
	c.expect(200, "POST", "/ai/ask", map[string]string{"question": "hello"}, &ans)
	if strings.Contains(llm.lastPrompt(), "JSON code block") {
		t.Fatal("tools offered although forbidden")
	}
}

func TestAutoTagging(t *testing.T) {
	o := setupOrgMail(t)
	c := o.user
	llm := &fakeLLM{}
	o.platform.expect(200, "PUT", "/platform/settings", map[string]any{"ai.localai_url": llm.serve(t), "ai.chat_model": "m"}, nil)
	c.expect(200, "PUT", "/admin/settings", map[string]any{"ai.enabled": true}, nil)
	tg := lastServer.tagger

	// Off by default: nothing is sent to the model.
	tg.Round(context.Background())
	if len(llm.prompts) != 0 {
		t.Fatal("tagged without being turned on")
	}
	// Only mail dated in the last days is tagged; the test mail is from 2030, so add a fresh one.
	err := o.st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error {
		uid := int64(500)
		_, err := tx.StoreMessage(store.NewMessage{TenantID: o.tn.ID, UserID: o.me.ID, AccountID: o.work.ID, MailboxID: o.inbox.ID, RemoteUID: &uid},
			mailparse.Parse([]byte("From: boss@work.example\r\nSubject: Deadline today\r\nDate: "+time.Now().Format(time.RFC1123Z)+"\r\n\r\nPlease send the report.\r\n")))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	c.expect(200, "PUT", "/me/prefs", map[string]any{"ai_auto_tag": true, "ai_scope": map[string]any{}}, nil)
	llm.answers = []string{`{"tags": ["Work", "report"], "importance": 1}`}
	tg.Round(context.Background())
	var page listPage
	c.expect(200, "GET", "/mail/messages?tag=work&importance=1", nil, &page)
	if subjects(page.Messages) != "Deadline today" || len(llm.prompts) != 1 {
		t.Fatalf("tagged: %s (%d prompts)", subjects(page.Messages), len(llm.prompts))
	}
	// Once looked at, a message is not sent again.
	tg.Round(context.Background())
	if len(llm.prompts) != 1 {
		t.Fatal("message tagged twice")
	}
	// The organization can forbid it.
	c.expect(200, "PUT", "/admin/settings", map[string]any{"ai.allow_auto_tag": false}, nil)
	var status struct{ Permissions map[string]bool }
	c.expect(200, "GET", "/ai/status", nil, &status)
	if status.Permissions["auto_tag"] {
		t.Fatal("auto-tag still allowed")
	}
}
