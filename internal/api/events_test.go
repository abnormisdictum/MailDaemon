package api

import (
	"bufio"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/events"
)

// readEvent returns the next SSE event name and data.
func readEvent(t *testing.T, r *bufio.Reader) (name, data string) {
	t.Helper()
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("event stream: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		case line == "" && name != "":
			return name, data
		}
	}
}

func TestEventStream(t *testing.T) {
	o := setupOrgMail(t)
	// Signed out, there is no stream.
	anon := newClient(t, o.user.srv)
	if got := anon.do("GET", "/events", nil, nil); got != http.StatusUnauthorized {
		t.Fatalf("anonymous stream: %d", got)
	}

	req, _ := http.NewRequest("GET", o.user.srv.URL+"/api/v1/events", nil)
	resp, err := o.user.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	r := bufio.NewReader(resp.Body)
	if name, _ := readEvent(t, r); name != "hello" {
		t.Fatalf("first event %q", name)
	}

	// A change made on another device (the same user, another session).
	other := newClient(t, o.user.srv)
	other.expect(200, "POST", "/auth/login", map[string]string{"email": "a@org.test", "password": "permanent password"}, nil)
	id := o.ids["Invoice 1"]
	other.expect(204, "PATCH", "/mail/messages/"+id, map[string]any{"seen": true}, nil)
	type ev struct{ name, data string }
	evs := make(chan ev, 8)
	go func() {
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimRight(line, "\r\n")
			if strings.HasPrefix(line, "event: ") {
				name := strings.TrimPrefix(line, "event: ")
				data, _ := r.ReadString('\n')
				evs <- ev{name, strings.TrimRight(strings.TrimPrefix(data, "data: "), "\r\n")}
			}
		}
	}()
	select {
	case e := <-evs:
		if e.name != "changed" || !strings.Contains(e.data, `"origin"`) {
			t.Fatalf("event %v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event after a change")
	}

	// Old mail is not announced as new.
	lastServer.AnnounceNewMail(t.Context(), o.me.ID, []string{id})
	select {
	case e := <-evs:
		if e.name == "mail" {
			t.Fatalf("old mail announced: %v", e)
		}
	case <-time.After(300 * time.Millisecond):
	}
}

func TestEventHubDropsForSlowClients(t *testing.T) {
	var h events.Hub
	s := h.Subscribe("u")
	for i := 0; i < 100; i++ {
		h.Publish("u", events.Event{Type: "mail"})
	}
	// The client missed events, so it is told to reload everything.
	if len(s.C) > cap(s.C) {
		t.Fatal("buffer overflowed")
	}
	changed := false
	for len(s.C) > 0 {
		if (<-s.C).Type == "changed" {
			changed = true
		}
	}
	if !changed {
		t.Fatal("slow client was not told to reload")
	}
	s.Close()
	if h.Listeners() != 0 || h.Has("u") {
		t.Fatal("stream still registered")
	}
}

func TestLoopbackRedirect(t *testing.T) {
	for u, want := range map[string]bool{
		"http://127.0.0.1:41234/sso":         true,
		"http://[::1]:41234/sso":             true,
		"http://localhost:41234/sso":         false,
		"https://127.0.0.1:41234/sso":        false,
		"http://127.0.0.1:41234/other":       false,
		"http://127.0.0.1:80/sso":            false,
		"http://127.0.0.1:41234/sso?x=1":     false,
		"http://evil.com@127.0.0.1:4444/sso": false,
		"http://127.0.0.1/sso":               false,
	} {
		if got := loopbackRedirect(u); got != want {
			t.Errorf("%s: got %v", u, got)
		}
	}
}
