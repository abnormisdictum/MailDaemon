// Package ai talks to a LocalAI (or any OpenAI-compatible) server.
package ai

import (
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
		hc = &http.Client{Timeout: 3 * time.Minute}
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
		return &ServerError{Status: resp.StatusCode, Message: msg}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("the AI server sent an unexpected answer: %w", err)
	}
	return nil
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
	Role    string `json:"role"` // system, user, assistant
	Content string `json:"content"`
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
