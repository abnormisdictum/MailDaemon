package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/abnormisdictum/maildaemon/internal/mailparse"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

func TestAI(t *testing.T) {
	srv, token, st := testServer(t)

	var mu sync.Mutex
	var lastPrompt, lastModel, lastSystem string
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Write([]byte(`{"data":[{"id":"small"},{"id":"big"}]}`))
		case "/v1/chat/completions":
			var req struct {
				Model    string                     `json:"model"`
				Messages []struct{ Content string } `json:"messages"`
				Stream   bool                       `json:"stream"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			lastPrompt, lastModel, lastSystem = req.Messages[len(req.Messages)-1].Content, req.Model, req.Messages[0].Content
			mu.Unlock()
			switch {
			case req.Stream && req.Model == "nostream":
				w.WriteHeader(400)
				w.Write([]byte(`{"error":{"message":"stream is not supported"}}`))
			case req.Stream:
				w.Header().Set("Content-Type", "text/event-stream")
				for _, part := range []string{"<think>checking</think>", "The invoice is ", "due Friday [1]."} {
					b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": part}}}})
					w.Write([]byte("data: " + string(b) + "\n\n"))
				}
				w.Write([]byte("data: [DONE]\n\n"))
			default:
				w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"The invoice is due Friday [1]."}}]}`))
			}
		}
	}))
	defer llm.Close()

	platform := newClient(t, srv)
	platform.expect(201, "POST", "/setup", map[string]string{"token": token, "instance_name": "T",
		"name": "P", "email": "p@example.com", "password": "platform password"}, nil)
	var tn store.Tenant
	platform.expect(201, "POST", "/platform/tenants", map[string]string{"name": "Org", "admin_name": "A",
		"admin_email": "a@org.test", "admin_password": "temporary password"}, &tn)
	a := newClient(t, srv)
	a.expect(200, "POST", "/auth/login", map[string]string{"email": "a@org.test", "password": "temporary password"}, nil)
	a.expect(200, "POST", "/me/password", map[string]string{"current_password": "temporary password", "new_password": "permanent password"}, nil)
	var me struct{ User store.User }
	a.expect(200, "GET", "/me", nil, &me)

	// Mail for this user and for another user of the same organization.
	var other store.User
	err := st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error {
		other = store.User{TenantID: tn.ID, Email: "o@org.test", Name: "O", Role: store.RoleUser, PasswordHash: "x"}
		if err := tx.CreateUser(&other); err != nil {
			return err
		}
		for _, u := range []store.User{me.User, other} {
			acct := store.MailAccount{ID: store.NewID(), TenantID: tn.ID, UserID: u.ID, Name: "M", Email: u.Email,
				InProtocol: "imap", InHost: "h", InPort: 993, InSecurity: "tls", InUsername: "u", InPassword: "x",
				SMTPHost: "h", SMTPPort: 465, SMTPSecurity: "tls", SyncIntervalMinutes: 5}
			if err := tx.CreateMailAccount(&acct); err != nil {
				return err
			}
			mb := store.Mailbox{AccountID: acct.ID, RemoteName: "INBOX", Name: "INBOX", Role: "inbox", Attributes: []string{}}
			if err := tx.UpsertMailbox(tn.ID, u.ID, &mb); err != nil {
				return err
			}
			msgs := []string{
				"From: Billing <billing@acme.test>\r\nSubject: Invoice 1234\r\nDate: Mon, 7 Dec 2026 10:00:00 +0100\r\n\r\nYour invoice of 500 SEK is due on Friday. Owner " + u.Email + "\r\n",
				"From: Bob <bob@x.test>\r\nSubject: Lunch\r\n\r\nPizza tomorrow?\r\n",
			}
			for _, raw := range msgs {
				if _, err := tx.StoreMessage(store.NewMessage{TenantID: tn.ID, UserID: u.ID, AccountID: acct.ID, MailboxID: mb.ID},
					mailparse.Parse([]byte(raw))); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	var status struct {
		Available bool
		Reason    string
	}
	a.expect(200, "GET", "/ai/status", nil, &status)
	if status.Available || !strings.Contains(status.Reason, "not set up") {
		t.Fatalf("status before setup: %+v", status)
	}
	platform.expect(200, "PUT", "/platform/settings", map[string]any{"ai.localai_url": llm.URL, "ai.chat_model": "small"}, nil)
	var test struct {
		OK     bool
		Models []string
	}
	platform.expect(200, "POST", "/platform/settings/test-localai", map[string]any{"url": llm.URL}, &test)
	if !test.OK || len(test.Models) != 2 {
		t.Fatalf("test connection: %+v", test)
	}
	a.expect(403, "POST", "/ai/ask", map[string]string{"question": "invoice?"}, nil) // organization has not allowed AI
	a.expect(200, "PUT", "/admin/settings", map[string]any{"ai.enabled": true}, nil)
	a.expect(200, "GET", "/ai/status", nil, &status)
	if !status.Available {
		t.Fatalf("status after enabling: %+v", status)
	}

	var ans struct {
		Answer  string
		Model   string
		Sources []store.AIDoc
	}
	a.expect(200, "POST", "/ai/ask", map[string]string{"question": "When is the invoice due?", "model": "big"}, &ans)
	if ans.Answer != "The invoice is due Friday [1]." || ans.Model != "big" || len(ans.Sources) == 0 || ans.Sources[0].Subject != "Invoice 1234" {
		t.Fatalf("ask: %+v", ans)
	}
	mu.Lock()
	prompt, model := lastPrompt, lastModel
	mu.Unlock()
	if model != "big" || !strings.Contains(prompt, "500 SEK") || !strings.Contains(prompt, "a@org.test") || strings.Contains(prompt, "o@org.test") {
		t.Fatalf("prompt must hold only the user's own mail:\n%s", prompt)
	}

	var sum struct{ Summary string }
	a.expect(200, "POST", "/ai/summarize", map[string]string{"message_id": ans.Sources[0].ID}, &sum)
	var draft struct{ Body string }
	a.expect(200, "POST", "/ai/draft", map[string]string{"message_id": ans.Sources[0].ID, "instruction": "Say I will pay"}, &draft)
	if sum.Summary == "" || draft.Body == "" {
		t.Fatal("summary and draft must return text")
	}
	// Another user's message cannot be summarized.
	var otherID string
	st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error {
		list, _, err := tx.ListMessages(other.ID, store.ListOptions{Limit: 1})
		if err == nil && len(list) > 0 {
			otherID = list[0].ID
		}
		return err
	})
	a.expect(404, "POST", "/ai/summarize", map[string]string{"message_id": otherID}, nil)

	// Streamed to the browser as newline-delimited JSON.
	events := a.stream("/ai/summarize", map[string]any{"message_id": ans.Sources[0].ID, "stream": true})
	var deltas string
	for _, e := range events {
		if e["type"] == "delta" {
			deltas += e["text"].(string)
		}
	}
	last := events[len(events)-1]
	if events[0]["type"] != "start" || deltas != "The invoice is due Friday [1]." || last["type"] != "done" || last["summary"] != deltas {
		t.Fatalf("stream events: %v", events)
	}
	// A model that refuses to stream falls back to a plain completion.
	events = a.stream("/ai/summarize", map[string]any{"message_id": ans.Sources[0].ID, "stream": true, "model": "nostream"})
	if last := events[len(events)-1]; last["type"] != "done" || last["summary"] != "The invoice is due Friday [1]." {
		t.Fatalf("fallback events: %v", events)
	}

	// Administrators' system prompts go into the system message, platform
	// first, with the data rule still last.
	platform.expect(200, "PUT", "/platform/settings", map[string]any{"ai.system_prompt": "Answer in British English."}, nil)
	a.expect(200, "PUT", "/admin/settings", map[string]any{"ai.system_prompt": "Line one.\nLine two."}, nil)
	a.expect(200, "POST", "/ai/summarize", map[string]string{"message_id": ans.Sources[0].ID}, &sum)
	mu.Lock()
	system := lastSystem
	mu.Unlock()
	p, o := strings.Index(system, "British English"), strings.Index(system, "Line one.\nLine two.")
	if p < 0 || o < p || !strings.HasSuffix(system, dataRule) {
		t.Fatalf("system message:\n%s", system)
	}
}
