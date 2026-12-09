package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// toolLLM answers chat requests with scripted replies: tool calls or text.
type toolLLM struct {
	mu       sync.Mutex
	replies  []map[string]any // assistant messages
	requests []toolRequest
	noTools  bool // reject requests with tools, as a model without a tool template
}

type toolRequest struct {
	Model    string           `json:"model"`
	Messages []map[string]any `json:"messages"`
	Tools    []map[string]any `json:"tools"`
	Stream   bool             `json:"stream"`
}

func (f *toolLLM) serve(t *testing.T) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req toolRequest
		json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests = append(f.requests, req)
		if f.noTools && len(req.Tools) > 0 {
			w.WriteHeader(400)
			w.Write([]byte(`{"error":{"message":"this model does not support tools"}}`))
			return
		}
		msg := map[string]any{"role": "assistant", "content": "No more answers."}
		if len(f.replies) > 0 {
			msg, f.replies = f.replies[0], f.replies[1:]
		}
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": msg["content"]}}}})
			w.Write([]byte("data: " + string(b) + "\n\ndata: [DONE]\n\n"))
			return
		}
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": msg}}})
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func call(id, name string, args any) map[string]any {
	b, _ := json.Marshal(args)
	return map[string]any{"id": id, "type": "function", "function": map[string]any{"name": name, "arguments": string(b)}}
}

// toolResults returns the content of the tool messages of a request.
func toolResults(req toolRequest) []string {
	var out []string
	for _, m := range req.Messages {
		if m["role"] == "tool" {
			out = append(out, m["content"].(string))
		}
	}
	return out
}

func TestAskManyMessages(t *testing.T) {
	o := setupOrgMail(t)
	c := o.user
	llm := &fakeLLM{}
	o.platform.expect(200, "PUT", "/platform/settings", map[string]any{"ai.localai_url": llm.serve(t), "ai.chat_model": "m"}, nil)
	c.expect(200, "PUT", "/admin/settings", map[string]any{"ai.enabled": true}, nil)

	// A count question with a sender and a period: the exact count and the
	// list are in the prompt, the period is not a search word.
	llm.answers = []string{"You got 2 invoices [1] [2]. See also [9]."}
	var ans struct {
		Answer  string
		Sources []struct {
			Ref     int
			ID      string
			Subject string
		}
	}
	c.expect(200, "POST", "/ai/ask", map[string]string{"question": "How many invoices from billing@shop.example did I get in December 2020?",
		"time_zone": "Europe/Stockholm"}, &ans)
	prompt := llm.lastPrompt()
	if !strings.Contains(prompt, "Count: exactly 2 messages containing all of the words invoic") ||
		!strings.Contains(prompt, "billing@shop.example") || !strings.Contains(prompt, "dated from 2020-12-01 up to (not including) 2021-01-01") ||
		strings.Contains(prompt, "Weekly news") || strings.Contains(prompt, "Dinner") {
		t.Fatalf("prompt:\n%s", prompt)
	}
	if len(ans.Sources) != 2 || ans.Sources[0].Ref != 1 || ans.Sources[1].Ref != 2 || !strings.HasPrefix(ans.Sources[0].Subject, "Invoice") {
		t.Fatalf("sources are the cited messages: %+v", ans.Sources)
	}

	// Nothing has the words in that period: everything of the period is counted.
	llm.answers = []string{"None."}
	c.expect(200, "POST", "/ai/ask", map[string]string{"question": "how many parcels in december 2020"}, &ans)
	if p := llm.lastPrompt(); !strings.Contains(p, "Count: exactly 5 messages dated from 2020-12-01") || !strings.Contains(p, "No message there contains all the words") {
		t.Fatalf("fallback prompt:\n%s", p)
	}

	// The AI scope limits the count too.
	c.expect(200, "PUT", "/me/prefs", map[string]any{"ai_scope": map[string]any{"accounts": []string{o.home.ID}, "mailboxes": []string{}}}, nil)
	c.expect(200, "POST", "/ai/ask", map[string]string{"question": "how many messages in december 2020"}, &ans)
	if p := llm.lastPrompt(); !strings.Contains(p, "Count: exactly 1 messages") || strings.Contains(p, "Invoice") {
		t.Fatalf("scoped prompt:\n%s", p)
	}
}

func TestAskWithTools(t *testing.T) {
	o := setupOrgMail(t)
	c := o.user
	llm := &toolLLM{}
	o.platform.expect(200, "PUT", "/platform/settings", map[string]any{"ai.localai_url": llm.serve(t), "ai.chat_model": "m",
		"ai.tools": true, "ai.tool_steps": 3}, nil)
	c.expect(200, "PUT", "/admin/settings", map[string]any{"ai.enabled": true}, nil)

	llm.replies = []map[string]any{
		{"role": "assistant", "content": "", "tool_calls": []any{
			call("a", "count_messages", map[string]any{"group_by": "sender", "after": "2020-12-01", "before": "2021-01-01"}),
			call("b", "search_messages", map[string]any{"from": "billing", "limit": 5}),
		}},
		{"role": "assistant", "content": "", "tool_calls": []any{call("c", "read_message", map[string]any{"id": o.ids["Invoice 2"]})}},
		{"role": "assistant", "content": "", "tool_calls": []any{call("d", "read_message", map[string]any{"id": "00000000-0000-0000-0000-000000000000"})}},
		{"role": "assistant", "content": "billing@shop.example sent the most: 2 invoices, the latest for 200 SEK."},
	}
	events := c.stream("/ai/ask", map[string]any{"question": "Who sent me the most mail in December 2020?", "stream": true})
	var statuses []string
	for _, e := range events {
		if e["type"] == "status" {
			statuses = append(statuses, e["text"].(string))
		}
	}
	done := events[len(events)-1]
	if done["type"] != "done" || done["search"] != "tools" || done["tool_calls"] != float64(4) {
		t.Fatalf("done: %v", done)
	}
	if !strings.Contains(strings.Join(statuses, "|"), "Counting 2020-12-01 – 2021-01-01") || !strings.Contains(strings.Join(statuses, "|"), "Reading a message") {
		t.Fatalf("statuses: %v", statuses)
	}
	if src := done["sources"].([]any); len(src) != 1 || src[0].(map[string]any)["subject"] != "Invoice 2" {
		t.Fatalf("sources: %v", src)
	}

	llm.mu.Lock()
	reqs := llm.requests
	llm.mu.Unlock()
	if len(reqs) != 4 || len(reqs[0].Tools) != 4 {
		t.Fatalf("requests: %d, tools offered: %d", len(reqs), len(reqs[0].Tools))
	}
	r1 := toolResults(reqs[1])
	if len(r1) != 2 || !strings.Contains(r1[0], `"total":5`) || !strings.Contains(r1[0], `{"key":"billing@shop.example","count":2}`) ||
		!strings.Contains(r1[1], `"total":2`) || !strings.Contains(r1[1], "Invoice 2") {
		t.Fatalf("first tool results: %v", r1)
	}
	r2 := toolResults(reqs[2])
	if !strings.Contains(r2[2], "Pay 200 SEK") {
		t.Fatalf("read result: %v", r2)
	}
	// After the step limit the model must answer, without tools.
	r3 := toolResults(reqs[3])
	if !strings.Contains(r3[3], "There is no message with id") || len(reqs[3].Tools) != 0 {
		t.Fatalf("last request: tools %d, results %v", len(reqs[3].Tools), r3)
	}

	// Tools only see the mail the AI may use.
	c.expect(200, "PUT", "/me/prefs", map[string]any{"ai_scope": map[string]any{"accounts": []string{o.home.ID}, "mailboxes": []string{}}}, nil)
	llm.mu.Lock()
	llm.requests = nil
	llm.replies = []map[string]any{
		{"role": "assistant", "content": "", "tool_calls": []any{
			call("a", "read_message", map[string]any{"id": o.ids["Invoice 1"]}),
			call("b", "search_messages", map[string]any{}),
			call("c", "search_messages", map[string]any{"folder": "Bills"}),
		}},
		{"role": "assistant", "content": "Only one message [1]."},
	}
	llm.mu.Unlock()
	c.expect(200, "POST", "/ai/ask", map[string]string{"question": "what is there?"}, nil)
	llm.mu.Lock()
	r := toolResults(llm.requests[1])
	llm.mu.Unlock()
	if !strings.Contains(r[0], "outside the mail the assistant may use") || !strings.Contains(r[1], `"total":1`) || strings.Contains(r[1], "Invoice") ||
		!strings.Contains(r[2], "no folder") {
		t.Fatalf("scoped tool results: %v", r)
	}

	// A model listed without tools answers the old way; a model that
	// rejects tools falls back too.
	o.platform.expect(200, "PUT", "/platform/settings", map[string]any{"ai.tool_models": "other"}, nil)
	llm.mu.Lock()
	llm.requests, llm.replies = nil, []map[string]any{{"role": "assistant", "content": "Plain."}}
	llm.mu.Unlock()
	var ans struct{ Answer, Search string }
	c.expect(200, "POST", "/ai/ask", map[string]string{"question": "dinner?"}, &ans)
	if ans.Answer != "Plain." || ans.Search == "tools" || len(llm.requests[0].Tools) != 0 {
		t.Fatalf("without tools: %+v", ans)
	}
	o.platform.expect(200, "PUT", "/platform/settings", map[string]any{"ai.tool_models": ""}, nil)
	llm.mu.Lock()
	llm.noTools, llm.requests, llm.replies = true, nil, []map[string]any{{"role": "assistant", "content": "Fallback."}}
	llm.mu.Unlock()
	var fb struct {
		Answer, Search string
		SearchNote     string `json:"search_note"`
	}
	c.expect(200, "POST", "/ai/ask", map[string]string{"question": "dinner?"}, &fb)
	if fb.Answer != "Fallback." || fb.Search == "tools" || !strings.Contains(fb.SearchNote, "could not use tools") {
		t.Fatalf("fallback: %+v", fb)
	}
}
