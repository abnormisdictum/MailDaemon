package api

import (
	"bufio"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/activity"
)

// openActivity opens the activity stream and returns its first snapshot and
// a way to read the next one.
func openActivity(t *testing.T, c *client) (resp *http.Response, next func() activity.Snapshot) {
	t.Helper()
	req, _ := http.NewRequest("GET", c.srv.URL+"/api/v1/admin/activity/stream", nil)
	resp, err := c.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return resp, nil
	}
	r := bufio.NewReader(resp.Body)
	return resp, func() activity.Snapshot {
		t.Helper()
		name, data := readEvent(t, r)
		if name != "activity" {
			t.Fatalf("event %q", name)
		}
		var s activity.Snapshot
		if err := json.Unmarshal([]byte(data), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
}

func TestActivityIsForAdminsOfTheirOwnOrganization(t *testing.T) {
	platform, admin, tn, _, _ := setupOrg(t)
	board := activity.New()
	lastServer.SetActivity(board)
	board.Set(activity.Item{ID: "mine", Name: "Mail sync", Detail: "a@org.test", Status: activity.Running, Tenant: tn.ID})
	board.Set(activity.Item{ID: "other", Name: "Mail sync", Detail: "x@other.test", Status: activity.Failed, Error: "boom", Tenant: "another-org"})

	// Not signed in: no stream. A member of an organization: no stream.
	anon := newClient(t, admin.srv)
	if got := anon.do("GET", "/admin/activity/stream", nil, nil); got != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", got)
	}
	admin.expect(201, "POST", "/admin/users", map[string]string{"email": "m@org.test", "name": "M", "role": "user", "password": "temporary password"}, nil)
	member := newClient(t, admin.srv)
	member.expect(200, "POST", "/auth/login", map[string]string{"email": "m@org.test", "password": "temporary password"}, nil)
	member.expect(200, "POST", "/me/password", map[string]string{"current_password": "temporary password", "new_password": "permanent password"}, nil)
	member.expect(403, "GET", "/admin/activity/stream", nil, nil)

	// An organization admin sees their own organization's, live.
	resp, next := openActivity(t, admin)
	defer resp.Body.Close()
	s := next()
	if len(s.Items) != 1 || s.Items[0].ID != "mine" || len(s.Errors) != 0 {
		t.Fatalf("organization admin sees %+v", s)
	}
	p := 40
	board.Set(activity.Item{ID: "mine", Name: "Mail sync", Detail: "a@org.test, Archive", Status: activity.Running, Pct: &p, Tenant: tn.ID})
	done := make(chan activity.Snapshot, 1)
	go func() { done <- next() }()
	select {
	case s = <-done:
		if len(s.Items) != 1 || s.Items[0].Pct == nil || *s.Items[0].Pct != 40 {
			t.Fatalf("pushed snapshot %+v", s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a change was not pushed")
	}

	// The platform admin in system administration sees everything.
	resp2, next2 := openActivity(t, platform)
	defer resp2.Body.Close()
	if s := next2(); len(s.Items) != 2 || s.Items[0].ID != "other" || len(s.Errors) != 1 {
		t.Fatalf("platform admin sees %+v", s)
	}
}
