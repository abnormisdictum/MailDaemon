package api

import (
	"encoding/json"
	"errors"
	"github.com/abnormisdictum/maildaemon/internal/actions"
	"github.com/abnormisdictum/maildaemon/internal/store"
	"net/http"
	"strings"
)

// problem is an RFC 9457 error body. Field names the input that was wrong,
// so the UI can show the message next to it.
type problem struct {
	Status int    `json:"status"`
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
	Code   string `json:"code,omitempty"`
	Field  string `json:"field,omitempty"`
}

func (p *problem) Error() string { return p.Detail }

func badRequest(field, detail string) *problem {
	return &problem{Status: http.StatusBadRequest, Title: "Invalid input", Detail: detail, Field: field}
}

func notFound() *problem {
	return &problem{Status: http.StatusNotFound, Title: "Not found", Detail: "It does not exist or you do not have access to it."}
}

func conflict(field, detail string) *problem {
	return &problem{Status: http.StatusConflict, Title: "Conflict", Detail: detail, Field: field}
}

func forbidden(detail string) *problem {
	return &problem{Status: http.StatusForbidden, Title: "Not allowed", Detail: detail}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeProblem(w http.ResponseWriter, p *problem) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(p.Status)
	_ = json.NewEncoder(w).Encode(p)
}

// fail writes err as a problem. Unknown errors are logged and reported as a
// generic 500 so internal details never reach the client.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	var p *problem
	if errors.As(err, &p) {
		writeProblem(w, p)
		return
	}
	var ae *actions.Error
	if errors.As(err, &ae) {
		writeProblem(w, badRequest(ae.Field, ae.Msg))
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, notFound())
		return
	}
	if errors.Is(err, store.ErrUnavailable) {
		s.log.Warn("database unavailable", "method", r.Method, "path", r.URL.Path, "err", err)
		w.Header().Set("Retry-After", "5")
		writeProblem(w, &problem{Status: http.StatusServiceUnavailable, Title: "Database unavailable",
			Detail: "The database is not answering, possibly while it switches to a standby. Try again in a few seconds.",
			Code:   "database_unavailable"})
		return
	}
	s.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	writeProblem(w, &problem{Status: http.StatusInternalServerError, Title: "Server error",
		Detail: "Something went wrong on the server. The details are in the server log."})
}

// decode reads a JSON body into v, rejecting unknown fields and bodies over 64 KiB.
func decode(w http.ResponseWriter, r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return badRequest("", "The request body is not valid JSON for this endpoint.")
	}
	return nil
}

// clean trims s and checks its length in characters.
func clean(field, label, s string, min, max int) (string, error) {
	s = strings.TrimSpace(s)
	n := len([]rune(s))
	if n < min || n > max {
		if min == 1 && n == 0 {
			return "", badRequest(field, label+" is required.")
		}
		return "", badRequest(field, label+" must be "+itoa(min)+" to "+itoa(max)+" characters.")
	}
	return s, nil
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}
