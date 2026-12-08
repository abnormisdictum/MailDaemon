package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// A handler that waits longer than the server's write timeout must still
// deliver its answer when wrapped in slow(), through the real middleware.
func TestSlowHandlerOutlivesWriteTimeout(t *testing.T) {
	s := &Server{log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	answer := func(w http.ResponseWriter, _ *http.Request) error {
		time.Sleep(600 * time.Millisecond)
		writeJSON(w, http.StatusOK, map[string]string{"summary": "done"})
		return nil
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/fast", s.handle(answer))
	mux.HandleFunc("/slow", s.handle(s.slow(5*time.Second, answer)))
	srv := httptest.NewUnstartedServer(s.logAndRecover(securityHeaders(mux)))
	srv.Config.WriteTimeout = 200 * time.Millisecond
	srv.Config.ReadTimeout = 200 * time.Millisecond
	srv.Start()
	defer srv.Close()

	get := func(path string) (int, string, error) {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), err
	}
	if code, body, err := get("/slow"); err != nil || code != 200 || body == "" {
		t.Fatalf("slow handler: %d %q %v", code, body, err)
	}
	// Without slow() the answer is lost, which is the bug this guards against.
	if code, body, err := get("/fast"); err == nil && code == 200 && body != "" {
		t.Fatalf("expected the plain handler to hit the write timeout, got %d %q", code, body)
	}
}
