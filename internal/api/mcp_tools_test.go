package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/abnormisdictum/maildaemon/internal/mailparse"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

const loanMail = "From: Bank <bank@bank.example>\r\nTo: pat@x.test\r\nSubject: Loan offer\r\nDate: Wed, 9 Dec 2020 10:00:00 +0000\r\n" +
	"MIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"b1\"\r\n\r\n" +
	"--b1\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" +
	"Hello Pat\r\nWe spoke about the loan.\r\nThe bank will call you tomorrow.\r\nPlease bring your ID.\r\n" +
	"Line five.\r\nLine six.\r\nLine seven.\r\nLine eight.\r\n" +
	"--b1\r\nContent-Type: text/plain; name=\"notes.txt\"\r\nContent-Disposition: attachment; filename=\"notes.txt\"\r\n\r\nStatement for November: 1200 SEK\r\n" +
	"--b1\r\nContent-Type: application/pdf; name=\"scan.pdf\"\r\nContent-Disposition: attachment; filename=\"scan.pdf\"\r\nContent-Transfer-Encoding: base64\r\n\r\nJVBERi0xLjQK\r\n" +
	"--b1--\r\n"

// addMail stores a raw message in the work inbox and returns its id.
func addMail(t *testing.T, o *orgMail, raw string) string {
	t.Helper()
	var id string
	uid := int64(100)
	err := o.st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) (err error) {
		id, err = tx.StoreMessage(store.NewMessage{TenantID: o.tn.ID, UserID: o.me.ID, AccountID: o.inbox.AccountID,
			MailboxID: o.inbox.ID, RemoteUID: &uid}, mailparse.Parse([]byte(raw)))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// mcpToken enables MCP for the organization and makes a token for c.
func mcpToken(t *testing.T, o *orgMail) string {
	t.Helper()
	o.user.expect(200, "PUT", "/admin/settings", map[string]any{"mcp.enabled": true}, nil)
	var created struct{ Token string }
	o.user.expect(201, "POST", "/me/mcp/tokens", map[string]any{"name": "Test", "days": 1}, &created)
	return created.Token
}

func toolResult(t *testing.T, base, tok, name string, args any) map[string]any {
	t.Helper()
	text, isErr := toolText(t, base, tok, name, args)
	if isErr {
		t.Fatalf("%s failed: %s", name, text)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%s: %v: %s", name, err, text)
	}
	return out
}

func toolNames(t *testing.T, base, tok string) string {
	t.Helper()
	_, out, _ := mcpCall(t, base, tok, rpc(2, "tools/list", nil))
	var names []string
	for _, x := range out["result"].(map[string]any)["tools"].([]any) {
		names = append(names, x.(map[string]any)["name"].(string))
	}
	return strings.Join(names, ",")
}

func TestMCPFindAndAttachments(t *testing.T) {
	o := setupOrgMail(t)
	base, tok := o.user.srv.URL, mcpToken(t, o)
	loan := addMail(t, o, loanMail)

	// Only where the words are: id, subject and the lines around the match.
	res := toolResult(t, base, tok, "find_in_messages", map[string]any{"query": "bank", "context_lines": 1})
	msgs := res["messages"].([]any)
	if res["total"] != float64(1) || len(msgs) != 1 {
		t.Fatalf("find: %v", res)
	}
	m := msgs[0].(map[string]any)
	ex, _ := m["excerpts"].([]any)
	if m["id"] != loan || m["subject"] != "Loan offer" || len(ex) != 1 ||
		ex[0] != "We spoke about the loan.\nThe bank will call you tomorrow.\nPlease bring your ID." {
		t.Fatalf("find result: %v", m)
	}
	if _, whole := m["text"]; whole || strings.Contains(ex[0].(string), "Line eight") {
		t.Fatalf("find must not return the whole message: %v", m)
	}
	// Without words there is nothing to point at: ids and headers only.
	res = toolResult(t, base, tok, "find_in_messages", map[string]any{"from": "billing@shop"})
	if res["total"] != float64(2) || strings.Contains(jsonText(res), "excerpts") {
		t.Fatalf("find by sender: %v", res)
	}
	if text, isErr := toolText(t, base, tok, "find_in_messages", map[string]any{"context_lines": 9}); !isErr || !strings.Contains(text, "context_lines") {
		t.Fatalf("bad context: %s", text)
	}

	// Attachments are a separate step.
	att := toolResult(t, base, tok, "list_attachments", map[string]any{"id": loan})["attachments"].([]any)
	if len(att) != 2 || att[0].(map[string]any)["filename"] != "notes.txt" || att[0].(map[string]any)["readable_as_text"] != true ||
		att[1].(map[string]any)["filename"] != "scan.pdf" || att[1].(map[string]any)["readable_as_text"] != false {
		t.Fatalf("attachments: %v", att)
	}
	txt, pdf := att[0].(map[string]any)["part_id"].(string), att[1].(map[string]any)["part_id"].(string)
	if got := toolResult(t, base, tok, "read_attachment", map[string]any{"part_id": txt}); !strings.Contains(got["text"].(string), "1200 SEK") {
		t.Fatalf("read attachment: %v", got)
	}
	if text, isErr := toolText(t, base, tok, "read_attachment", map[string]any{"part_id": pdf}); !isErr || !strings.Contains(text, "cannot be read as text") {
		t.Fatalf("pdf: %s", text)
	}
	if text, isErr := toolText(t, base, tok, "read_attachment", map[string]any{"part_id": "nonsense"}); !isErr || !strings.Contains(text, "no attachment") {
		t.Fatalf("unknown part: %s", text)
	}

	// The user's AI access setting applies, and so does ownership.
	o.user.expect(200, "PUT", "/me/prefs", map[string]any{"ai_scope": map[string]any{"accounts": []string{o.home.ID}, "mailboxes": []string{}}}, nil)
	if res = toolResult(t, base, tok, "find_in_messages", map[string]any{"query": "bank"}); res["total"] != float64(0) {
		t.Fatalf("find outside the scope: %v", res)
	}
	for _, c := range []struct {
		tool string
		args map[string]any
	}{{"list_attachments", map[string]any{"id": loan}}, {"read_attachment", map[string]any{"part_id": txt}}} {
		if text, isErr := toolText(t, base, tok, c.tool, c.args); !isErr || !strings.Contains(text, "outside the mail") {
			t.Fatalf("%s outside the scope: %s", c.tool, text)
		}
	}
	o.user.expect(200, "PUT", "/me/prefs", map[string]any{"ai_scope": map[string]any{}}, nil)
	o.user.expect(201, "POST", "/admin/users", map[string]string{"email": "eve@org.test", "name": "Eve", "role": "user", "password": "temporary password"}, nil)
	eve := newClient(t, o.user.srv)
	eve.expect(200, "POST", "/auth/login", map[string]string{"email": "eve@org.test", "password": "temporary password"}, nil)
	eve.expect(200, "POST", "/me/password", map[string]string{"current_password": "temporary password", "new_password": "eve's own password"}, nil)
	var eveTok struct{ Token string }
	eve.expect(201, "POST", "/me/mcp/tokens", map[string]any{"name": "Eve's", "days": 1}, &eveTok)
	if text, isErr := toolText(t, base, eveTok.Token, "read_attachment", map[string]any{"part_id": txt}); !isErr || !strings.Contains(text, "no attachment") {
		t.Fatalf("another user's attachment: %s", text)
	}
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestMCPWriteToolsNeedTheUsersPermission(t *testing.T) {
	o := setupOrgMail(t)
	c, base, tok := o.user, o.user.srv.URL, mcpToken(t, o)
	inv1, inv2 := o.ids["Invoice 1"], o.ids["Invoice 2"]

	// Off by default: not listed, and refused.
	if names := toolNames(t, base, tok); strings.Contains(names, "mark_read") || strings.Contains(names, "draft_") {
		t.Fatalf("write tools listed without permission: %s", names)
	}
	_, out, _ := mcpCall(t, base, tok, rpc(3, "tools/call", map[string]any{"name": "mark_read", "arguments": map[string]any{"ids": []string{inv1}}}))
	if e, _ := out["error"].(map[string]any); e == nil || !strings.Contains(e["message"].(string), "has not allowed") {
		t.Fatalf("write without permission: %v", out)
	}
	var prefs struct {
		MCPWrite bool `json:"mcp_write"`
	}
	c.expect(200, "PUT", "/me/prefs", map[string]any{"mcp_write": true}, nil)
	if names := toolNames(t, base, tok); !strings.Contains(names, "mark_read,tag_messages,move_messages,draft_reply,draft_message") {
		t.Fatalf("write tools not listed after permission: %s", names)
	}
	// A client that does not know the setting leaves it as it is.
	c.expect(200, "PUT", "/me/prefs", map[string]any{"ai_auto_tag": false}, nil)
	if c.expect(200, "GET", "/me/prefs", nil, &prefs); !prefs.MCPWrite {
		t.Fatal("saving other preferences must not turn the permission off")
	}

	// Mark read and unread: two changed, the unknown id is reported.
	res := toolResult(t, base, tok, "mark_read", map[string]any{"ids": []string{inv1, inv2, "00000000-0000-0000-0000-000000000000"}})
	failed := res["failed"].([]any)
	if res["changed"] != float64(2) || len(failed) != 1 || !strings.Contains(failed[0].(map[string]any)["reason"].(string), "no such message") {
		t.Fatalf("mark_read: %v", res)
	}
	unread := func() string {
		return jsonText(toolResult(t, base, tok, "search_messages", map[string]any{"unread": true, "account": "work@x.test", "folder": "INBOX"})["total"])
	}
	if unread() != "1" {
		t.Fatalf("unread after marking read: %s", unread())
	}
	toolResult(t, base, tok, "mark_read", map[string]any{"ids": []string{inv1}, "read": false})
	if unread() != "2" {
		t.Fatalf("unread after marking one unread: %s", unread())
	}

	// Tags are normalized, added and removed.
	toolResult(t, base, tok, "tag_messages", map[string]any{"ids": []string{inv1, inv2}, "add": []string{" Bank ", "Pay later"}})
	if r := toolResult(t, base, tok, "search_messages", map[string]any{"tag": "pay later"}); r["total"] != float64(2) {
		t.Fatalf("tagged: %v", r)
	}
	toolResult(t, base, tok, "tag_messages", map[string]any{"ids": []string{inv2}, "remove": []string{"bank"}})
	if r := toolResult(t, base, tok, "search_messages", map[string]any{"tag": "bank"}); r["total"] != float64(1) {
		t.Fatalf("after removing a tag: %v", r)
	}
	if text, isErr := toolText(t, base, tok, "tag_messages", map[string]any{"ids": []string{inv1}}); !isErr || !strings.Contains(text, "tags to add") {
		t.Fatalf("no tags: %s", text)
	}

	// Move within an account; never across accounts.
	res = toolResult(t, base, tok, "move_messages", map[string]any{"ids": []string{inv1, o.ids["Dinner"]}, "folder": "Bills", "account": "work@x.test"})
	failed = res["failed"].([]any)
	if res["changed"] != float64(1) || len(failed) != 1 || !strings.Contains(failed[0].(map[string]any)["reason"].(string), "same account") {
		t.Fatalf("move: %v", res)
	}
	if r := toolResult(t, base, tok, "search_messages", map[string]any{"folder": "Bills"}); r["total"] != float64(1) {
		t.Fatalf("in Bills: %v", r)
	}
	if text, isErr := toolText(t, base, tok, "move_messages", map[string]any{"ids": []string{inv2}, "folder": "Nowhere"}); !isErr || !strings.Contains(text, "no folder") {
		t.Fatalf("unknown folder: %s", text)
	}

	// Drafts are saved, not sent.
	d := toolResult(t, base, tok, "draft_reply", map[string]any{"id": inv2, "body": "Thanks, paid.", "reply_all": true})
	if d["saved_in"] != "Drafts from MailDaemon" || !strings.EqualFold(d["account"].(string), "work@x.test") || d["subject"] != "Re: Invoice 2" {
		t.Fatalf("draft_reply: %v", d)
	}
	read := toolResult(t, base, tok, "read_message", map[string]any{"id": d["draft_id"]})
	text := read["text"].(string)
	if !strings.HasPrefix(text, "Thanks, paid.") || !strings.Contains(text, "> Pay 200 SEK") || !strings.Contains(jsonText(read), "billing@shop.example") {
		t.Fatalf("draft text: %v", read)
	}
	d = toolResult(t, base, tok, "draft_message", map[string]any{"account": "home@x.test", "to": "mum@family.example", "subject": "Sunday", "body": "Yes, see you."})
	if !strings.EqualFold(d["account"].(string), "home@x.test") {
		t.Fatalf("draft_message: %v", d)
	}
	if text, isErr := toolText(t, base, tok, "draft_message", map[string]any{"account": "home@x.test", "to": "not an address", "subject": "x", "body": "y"}); !isErr || !strings.Contains(text, "Check the addresses") {
		t.Fatalf("bad address: %s", text)
	}

	// The user's AI access setting limits changes too.
	c.expect(200, "PUT", "/me/prefs", map[string]any{"ai_scope": map[string]any{"accounts": []string{o.home.ID}, "mailboxes": []string{}}}, nil)
	res = toolResult(t, base, tok, "mark_read", map[string]any{"ids": []string{inv2}})
	if res["changed"] != float64(0) || !strings.Contains(jsonText(res["failed"]), "outside the mail") {
		t.Fatalf("change outside the scope: %v", res)
	}
	if text, isErr := toolText(t, base, tok, "draft_message", map[string]any{"account": "work@x.test", "to": "a@b.example", "subject": "x", "body": "y"}); !isErr || !strings.Contains(text, "outside the mail") {
		t.Fatalf("draft outside the scope: %s", text)
	}
	c.expect(200, "PUT", "/me/prefs", map[string]any{"ai_scope": map[string]any{}}, nil)

	// Another user's client cannot change this user's mail, even with its own permission.
	c.expect(201, "POST", "/admin/users", map[string]string{"email": "eve@org.test", "name": "Eve", "role": "user", "password": "temporary password"}, nil)
	eve := newClient(t, c.srv)
	eve.expect(200, "POST", "/auth/login", map[string]string{"email": "eve@org.test", "password": "temporary password"}, nil)
	eve.expect(200, "POST", "/me/password", map[string]string{"current_password": "temporary password", "new_password": "eve's own password"}, nil)
	eve.expect(200, "PUT", "/me/prefs", map[string]any{"mcp_write": true}, nil)
	var eveTok struct{ Token string }
	eve.expect(201, "POST", "/me/mcp/tokens", map[string]any{"name": "Eve's", "days": 1}, &eveTok)
	res = toolResult(t, base, eveTok.Token, "mark_read", map[string]any{"ids": []string{inv2}})
	if res["changed"] != float64(0) {
		t.Fatalf("another user's message was changed: %v", res)
	}

	// Turning it off ends it at once, and both changes are logged.
	c.expect(200, "PUT", "/me/prefs", map[string]any{"mcp_write": false}, nil)
	if names := toolNames(t, base, tok); strings.Contains(names, "mark_read") {
		t.Fatalf("still listed after turning it off: %s", names)
	}
	if text, _ := toolText(t, base, tok, "count_messages", map[string]any{}); !strings.Contains(text, "total") {
		t.Fatalf("reading still works: %s", text)
	}
}
