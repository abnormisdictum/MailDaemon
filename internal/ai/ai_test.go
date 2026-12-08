package ai

import (
	"context"
	"encoding/json"
	"errors"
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
		case "/v1/embeddings":
			var req struct {
				Input      []string `json:"input"`
				Dimensions int      `json:"dimensions"`
			}
			json.NewDecoder(r.Body).Decode(&req)
			var data []map[string]any
			for i := range req.Input {
				data = append(data, map[string]any{"index": i, "embedding": make([]float32, 384)})
			}
			json.NewEncoder(w).Encode(map[string]any{"data": data})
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
	vecs, err := c.Embed(context.Background(), "minilm", 384, []string{"a", "b"})
	if err != nil || len(vecs) != 2 || len(vecs[1]) != 384 {
		t.Fatalf("embed %v %v", len(vecs), err)
	}
	var dimErr *DimensionError
	if _, err := c.Embed(context.Background(), "minilm", 768, []string{"a"}); !errors.As(err, &dimErr) || dimErr.Got != 384 {
		t.Fatalf("want dimension error, got %v", err)
	}
	if _, err := c.Chat(context.Background(), "", nil); err == nil {
		t.Fatal("empty model must fail")
	}
}
