package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			w.WriteHeader(401)
			w.Write([]byte(`{"error":{"message":"bad key"}}`))
			return
		}
		switch r.URL.Path {
		case "/v1/models":
			w.Write([]byte(`{"data":[{"id":"qwen3"},{"id":"llama-3.1-8b"}]}`))
		case "/v1/chat/completions":
			var req struct {
				Model    string    `json:"model"`
				Messages []Message `json:"messages"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{
				"role": "assistant", "content": "<think>hmm</think>\n\nModel " + req.Model + " says: " + req.Messages[len(req.Messages)-1].Content}}}})
		}
	}))
	defer srv.Close()

	c := Client{BaseURL: srv.URL + "/", APIKey: "k"}
	models, err := c.Models(context.Background())
	if err != nil || len(models) != 2 || models[0] != "llama-3.1-8b" {
		t.Fatalf("models %v %v", models, err)
	}
	out, err := c.Chat(context.Background(), "qwen3", []Message{{Role: "user", Content: "hi"}})
	if err != nil || out != "Model qwen3 says: hi" {
		t.Fatalf("chat %q %v", out, err)
	}
	if _, err := (Client{BaseURL: srv.URL}).Models(context.Background()); err == nil {
		t.Fatal("missing key must fail")
	}
	if _, err := (Client{}).Models(context.Background()); err != ErrNotConfigured {
		t.Fatalf("want ErrNotConfigured, got %v", err)
	}
	if _, err := c.Chat(context.Background(), "", nil); err == nil {
		t.Fatal("empty model must fail")
	}
}
