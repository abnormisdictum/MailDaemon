// Package ai talks to a LocalAI (or any OpenAI-compatible) server.
package ai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Client is one configured server.
type Client struct {
	BaseURL string // e.g. http://192.168.1.20:8080, without /v1
	APIKey  string
	HTTP    *http.Client
}

// ErrNotConfigured means no server URL is set.
var ErrNotConfigured = errors.New("the AI assistant is not set up: a platform administrator must enter the LocalAI URL in System settings")

func (c Client) do(ctx context.Context, method, path string, body, out any) error {
	if c.BaseURL == "" {
		return ErrNotConfigured
	}
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BaseURL, "/")+path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Minute} // callers set shorter deadlines
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach the AI server: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return serverError(resp.StatusCode, data)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("the AI server sent an unexpected answer: %w", err)
	}
	return nil
}

func serverError(status int, data []byte) *ServerError {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(data, &e)
	msg := e.Error.Message
	if msg == "" {
		msg = strings.TrimSpace(string(data))
		if len(msg) > 300 {
			msg = msg[:300]
		}
	}
	return &ServerError{Status: status, Message: msg}
}

// Models lists the model ids the server offers, sorted.
func (c Client) Models(ctx context.Context) ([]string, error) {
	var r struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/models", nil, &r); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(r.Data))
	for _, m := range r.Data {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// Message is one chat message.
type Message struct {
	Role    string `json:"role"` // system, user, assistant, tool
	Content string `json:"content"`
	// For tool calling (see ChatTools): the calls an assistant message
	// makes, and the call a tool message answers.
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// Chat returns the model's reply.
func (c Client) Chat(ctx context.Context, model string, messages []Message) (string, error) {
	if model == "" {
		return "", errors.New("no model is selected: a platform administrator must choose one in System settings")
	}
	var r struct {
		Choices []struct {
			Message Message `json:"message"`
		} `json:"choices"`
	}
	req := map[string]any{"model": model, "messages": messages, "temperature": 0.2, "stream": false}
	if err := c.do(ctx, http.MethodPost, "/v1/chat/completions", req, &r); err != nil {
		return "", err
	}
	if len(r.Choices) == 0 {
		return "", errors.New("the AI server returned no answer")
	}
	return StripThinking(r.Choices[0].Message.Content), nil
}

// ErrNoStreaming means the server or model refused a streamed request.
var ErrNoStreaming = errors.New("the AI server does not stream for this model")

// Event is one piece of a streamed reply.
type Event struct {
	Text     string // visible answer text
	Thinking bool   // the model is reasoning (its reasoning is not passed on)
}

// ChatStream asks for a streamed reply and calls onEvent as it arrives. It
// returns the whole reply, with any reasoning removed, and whether the
// server really streamed: a server that ignores "stream" and answers in one
// piece still works (streamed is false). A server that rejects streaming
// returns ErrNoStreaming, so the caller can fall back to Chat.
func (c Client) ChatStream(ctx context.Context, model string, messages []Message, onEvent func(Event)) (reply string, streamed bool, err error) {
	if model == "" {
		return "", false, errors.New("no model is selected: a platform administrator must choose one in System settings")
	}
	if c.BaseURL == "" {
		return "", false, ErrNotConfigured
	}
	body, _ := json.Marshal(map[string]any{"model": model, "messages": messages, "temperature": 0.2, "stream": true})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{} // no overall timeout: a stream may run long; ctx bounds it
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", false, fmt.Errorf("cannot reach the AI server: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		se := serverError(resp.StatusCode, data)
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && strings.Contains(strings.ToLower(se.Message), "stream") {
			return "", false, ErrNoStreaming
		}
		return "", false, se
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		// The server ignored "stream" and sent a whole completion.
		data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if err != nil {
			return "", false, err
		}
		var r struct {
			Choices []struct {
				Message Message `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(data, &r); err != nil || len(r.Choices) == 0 {
			return "", false, errors.New("the AI server sent an unexpected answer")
		}
		reply = StripThinking(r.Choices[0].Message.Content)
		onEvent(Event{Text: reply})
		return reply, false, nil
	}

	var raw strings.Builder
	var think thinkFilter
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data:") {
			continue // comments, event names, keep-alives
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var chunk struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					Reasoning        string `json:"reasoning"`
				} `json:"delta"`
			} `json:"choices"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Error != nil {
			return "", true, &ServerError{Status: http.StatusOK, Message: chunk.Error.Message}
		}
		if raw.Len() > 4<<20 {
			return "", true, errors.New("the AI reply is too long")
		}
		for _, ch := range chunk.Choices {
			if ch.Delta.ReasoningContent != "" || ch.Delta.Reasoning != "" {
				onEvent(Event{Thinking: true})
			}
			if ch.Delta.Content == "" {
				continue
			}
			raw.WriteString(ch.Delta.Content)
			visible, thinking := think.write(ch.Delta.Content)
			if thinking {
				onEvent(Event{Thinking: true})
			}
			if visible != "" {
				onEvent(Event{Text: visible})
			}
		}
	}
	if err := sc.Err(); err != nil {
		if ctx.Err() != nil {
			return "", true, ctx.Err()
		}
		return "", true, fmt.Errorf("the AI server stopped sending: %w", err)
	}
	return StripThinking(raw.String()), true, nil
}

// thinkFilter hides a leading <think>…</think> block from streamed text,
// even when its tags are split across chunks.
type thinkFilter struct {
	pending  string // text that may still turn out to be a tag
	started  bool   // past any leading whitespace
	inThink  bool
	finished bool // the think block, if any, is over
}

func (f *thinkFilter) write(s string) (visible string, thinking bool) {
	if f.finished {
		return s, false
	}
	f.pending += s
	for {
		if f.inThink {
			if i := strings.Index(f.pending, "</think>"); i >= 0 {
				f.inThink, f.finished = false, true
				rest := strings.TrimLeft(f.pending[i+len("</think>"):], " \t\r\n")
				f.pending = ""
				return rest, true
			}
			// Keep only what could be the start of "</think>".
			if n := len(f.pending); n > len("</think>") {
				f.pending = f.pending[n-len("</think>"):]
			}
			return "", true
		}
		t := strings.TrimLeft(f.pending, " \t\r\n")
		if t == "" {
			return "", false
		}
		if strings.HasPrefix(t, "<think>") {
			f.inThink, f.pending = true, t[len("<think>"):]
			continue
		}
		if strings.HasPrefix("<think>", t) {
			return "", false // could still become <think>
		}
		f.finished = true
		out := t
		f.pending = ""
		return out, false
	}
}

// Embed returns one embedding per input. dims is the dimension count the
// administrator configured; it is passed to the server (for models that can
// shorten their output) and the result is checked against it.
func (c Client) Embed(ctx context.Context, model string, dims int, inputs []string) ([][]float32, error) {
	if model == "" {
		return nil, errors.New("no embedding model is selected")
	}
	var r struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	req := map[string]any{"model": model, "input": inputs, "dimensions": dims}
	if err := c.do(ctx, http.MethodPost, "/v1/embeddings", req, &r); err != nil {
		return nil, err
	}
	if len(r.Data) != len(inputs) {
		return nil, fmt.Errorf("the AI server returned %d embeddings for %d texts", len(r.Data), len(inputs))
	}
	out := make([][]float32, len(inputs))
	for i, d := range r.Data {
		idx := d.Index
		if idx < 0 || idx >= len(out) || out[idx] != nil {
			idx = i
		}
		if len(d.Embedding) != dims {
			return nil, &DimensionError{Got: len(d.Embedding), Want: dims}
		}
		out[idx] = d.Embedding
	}
	return out, nil
}

// ServerError is an error answer from the AI server (as opposed to the
// server being unreachable). For an embedding, it usually concerns that input,
// for example text longer than the model or server accepts.
type ServerError struct {
	Status  int
	Message string
}

func (e *ServerError) Error() string {
	return fmt.Sprintf("the AI server answered HTTP %d: %s", e.Status, e.Message)
}

// DimensionError means the model's vectors do not have the configured size.
type DimensionError struct{ Got, Want int }

func (e *DimensionError) Error() string {
	return fmt.Sprintf("The embedding model returns %d dimensions, but Embedding dimensions is set to %d. Set it to %d or choose another model.", e.Got, e.Want, e.Got)
}

// StripThinking removes a <think>…</think> block that reasoning models put
// before their answer.
func StripThinking(s string) string {
	if i := strings.Index(s, "</think>"); i >= 0 && strings.HasPrefix(strings.TrimSpace(s), "<think>") {
		s = s[i+len("</think>"):]
	}
	return strings.TrimSpace(s)
}
