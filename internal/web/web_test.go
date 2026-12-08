package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandler(t *testing.T) {
	h := Handler()
	for _, c := range []struct {
		path, want string
		status     int
	}{
		{"/", "<!doctype html>", 200},
		{"/mail", "<!doctype html>", 200},  // an app route, though mail/ is a folder of scripts
		{"/mail/", "<!doctype html>", 200}, // never a directory listing
		{"/account", "<!doctype html>", 200},
		{"/mail/index.js", "export async function mailView", 200},
		{"/ui.js", "export function icon", 200},
		{"/missing.js", "", 404},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, c.path, nil))
		if rec.Code != c.status {
			t.Errorf("%s: status %d, want %d", c.path, rec.Code, c.status)
			continue
		}
		if c.want != "" && !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: body does not contain %q", c.path, c.want)
		}
	}
}
