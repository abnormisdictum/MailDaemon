package ai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestThinkFilter(t *testing.T) {
	cases := []struct {
		chunks []string
		want   string
	}{
		{[]string{"Hello", " world"}, "Hello world"},
		{[]string{"<thi", "nk>reason", "ing</th", "ink>\n\nAnswer", " here"}, "Answer here"},
		{[]string{"\n", "<think>", "x", "</think>", "A"}, "A"},
		{[]string{"<", "b>bold</b>"}, "<b>bold</b>"},
		{[]string{"No <think> later"}, "No <think> later"},
	}
	for _, c := range cases {
		var f thinkFilter
		var got strings.Builder
		for _, ch := range c.chunks {
			v, _ := f.write(ch)
			got.WriteString(v)
		}
		if got.String() != c.want {
			t.Errorf("%q: got %q, want %q", c.chunks, got.String(), c.want)
		}
	}
}

func TestChatStream(t *testing.T) {
	mode := "sse"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode {
		case "sse":
			w.Header().Set("Content-Type", "text/event-stream")
			for _, d := range []string{`{"choices":[{"delta":{"reasoning_content":"hmm"}}]}`,
				`{"choices":[{"delta":{"content":"<think>a</think>"}}]}`,
				`{"choices":[{"delta":{"content":"Due "}}]}`, `{"choices":[{"delta":{"content":"Friday."}}]}`} {
				fmt.Fprintf(w, "data: %s\n\n", d)
				w.(http.Flusher).Flush()
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
		case "json":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"Whole answer."}}]}`))
		case "refuse":
			w.WriteHeader(400)
			w.Write([]byte(`{"error":{"message":"streaming is not supported by this backend"}}`))
		case "fail":
			w.WriteHeader(500)
			w.Write([]byte(`{"error":{"message":"model crashed"}}`))
		}
	}))
	defer srv.Close()
	c := Client{BaseURL: srv.URL}
	ctx := context.Background()

	var text strings.Builder
	thinking := 0
	reply, streamed, err := c.ChatStream(ctx, "m", nil, func(e Event) {
		if e.Thinking {
			thinking++
		}
		text.WriteString(e.Text)
	})
	if err != nil || !streamed || reply != "Due Friday." || text.String() != "Due Friday." || thinking == 0 {
		t.Fatalf("sse: %q %v %v, events %q, thinking %d", reply, streamed, err, text.String(), thinking)
	}

	mode = "json"
	text.Reset()
	reply, streamed, err = c.ChatStream(ctx, "m", nil, func(e Event) { text.WriteString(e.Text) })
	if err != nil || streamed || reply != "Whole answer." || text.String() != "Whole answer." {
		t.Fatalf("json: %q %v %v", reply, streamed, err)
	}

	mode = "refuse"
	if _, _, err = c.ChatStream(ctx, "m", nil, func(Event) {}); !errors.Is(err, ErrNoStreaming) {
		t.Fatalf("refuse: %v", err)
	}
	mode = "fail"
	var se *ServerError
	if _, _, err = c.ChatStream(ctx, "m", nil, func(Event) {}); !errors.As(err, &se) {
		t.Fatalf("fail: %v", err)
	}
}
