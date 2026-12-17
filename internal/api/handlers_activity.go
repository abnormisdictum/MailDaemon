package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/store"
)

// activityGap is the least time between two snapshots sent to one viewer, so
// a busy server costs a viewer at most two updates a second.
const activityGap = 500 * time.Millisecond

// activityStream (GET /api/v1/admin/activity/stream) pushes what the server
// does in the background to an admin as it changes: a platform admin working
// in the system sees all of it, anyone else only their own organization's.
// Nothing is sent while nothing changes. Secrets never reach the board.
func (s *Server) activityStream(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	tenant, all := p.User.TenantID, p.User.Role == store.RolePlatformAdmin
	write := openStream(w)
	changed, stop := s.board.Watch()
	defer stop()

	send := func() error {
		body, _ := json.Marshal(s.board.Snapshot(tenant, all))
		return write("event: activity\ndata: " + string(body) + "\n\n")
	}
	if err := write("retry: 3000\n"); err != nil || send() != nil {
		return nil
	}
	beat := time.NewTicker(eventHeartbeat)
	defer beat.Stop()
	lastCheck := time.Now()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-changed:
			if send() != nil {
				return nil
			}
			select { // changes during the gap make the next snapshot
			case <-r.Context().Done():
				return nil
			case <-time.After(activityGap):
			}
		case <-beat.C:
			if time.Since(lastCheck) > eventRecheck {
				lastCheck = time.Now()
				// Signed out, or no longer an admin: the stream ends.
				if q, err := s.loadPrincipal(r); errors.Is(err, errNoSession) || (err == nil && !q.isAdmin()) {
					_ = write("event: signedout\ndata: {}\n\n")
					return nil
				}
			}
			if write(": ping\n\n") != nil {
				return nil
			}
		}
	}
}
