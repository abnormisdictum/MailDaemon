package server

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func get(t *testing.T, h http.Handler, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestEndpoints(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ok := func(context.Context) error { return nil }
	down := func(context.Context) error { return errors.New("db down") }

	tests := []struct {
		name   string
		ready  Checker
		method string
		path   string
		want   int
	}{
		{"liveness", down, "GET", "/healthz", http.StatusOK},
		{"ready", ok, "GET", "/readyz", http.StatusOK},
		{"not ready", down, "GET", "/readyz", http.StatusServiceUnavailable},
		{"wrong method", ok, "POST", "/healthz", http.StatusMethodNotAllowed},
		{"unknown path", ok, "GET", "/nope", http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := get(t, New(log, tt.ready), tt.method, tt.path)
			if rec.Code != tt.want {
				t.Fatalf("got %d, want %d", rec.Code, tt.want)
			}
			if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatal("security headers missing")
			}
		})
	}
}

func TestReadyzHidesErrorDetails(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rec := get(t, New(log, func(context.Context) error { return errors.New("secret detail") }), "GET", "/readyz")
	if body := rec.Body.String(); body != "{\"status\":\"unavailable\"}\n" {
		t.Fatalf("unexpected body %q", body)
	}
}
