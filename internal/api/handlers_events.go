package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/events"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

const (
	eventHeartbeat = 25 * time.Second // keeps proxies from closing a quiet stream
	eventRecheck   = 2 * time.Minute  // how often the session is checked to still exist
	eventWriteWait = 30 * time.Second
)

// eventStream (GET /api/v1/events) is a Server-Sent Events stream of what
// changes in the user's mail: "mail" for new messages and "changed" for
// anything else, so open clients can update and notify without polling.
// Events missed while disconnected are not replayed: clients reload
// everything when they connect.
func (s *Server) eventStream(w http.ResponseWriter, r *http.Request) error {
	p := current(r)
	write := openStream(w)
	sub := s.hub.Subscribe(p.User.ID)
	defer sub.Close()
	if err := write("retry: 5000\nevent: hello\ndata: {}\n\n"); err != nil {
		return nil
	}
	beat := time.NewTicker(eventHeartbeat)
	defer beat.Stop()
	lastCheck := time.Now()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case e := <-sub.C:
			body, _ := json.Marshal(e)
			if err := write("event: " + e.Type + "\ndata: " + string(body) + "\n\n"); err != nil {
				return nil
			}
		case <-beat.C:
			if time.Since(lastCheck) > eventRecheck {
				lastCheck = time.Now()
				if _, err := s.loadPrincipal(r); errors.Is(err, errNoSession) {
					_ = write("event: signedout\ndata: {}\n\n")
					return nil
				}
			}
			if err := write(": ping\n\n"); err != nil {
				return nil
			}
		}
	}
}

// openStream starts a Server-Sent Events response and returns the function
// that writes to it. The stream outlives the server's read and write limits.
func openStream(w http.ResponseWriter) func(text string) error {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // nginx: do not hold events back
	w.WriteHeader(http.StatusOK)
	return func(text string) error {
		if err := rc.SetWriteDeadline(time.Now().Add(eventWriteWait)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}
		if _, err := io.WriteString(w, text); err != nil {
			return err
		}
		return rc.Flush()
	}
}

// AnnounceNewMail tells a user's open event streams about messages that
// arrived in the inbox, with what a notification shows. It does nothing when
// no stream is open.
func (s *Server) AnnounceNewMail(ctx context.Context, userID string, ids []string) {
	if len(ids) == 0 || !s.hub.Has(userID) {
		return
	}
	var msgs []store.PushMessage
	if err := s.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		msgs, err = tx.NewInboxMail(userID, ids)
		return err
	}); err != nil {
		s.log.Warn("cannot announce new mail", "user", userID, "err", err)
		return
	}
	if len(msgs) == 0 {
		return
	}
	e := events.Event{Type: "mail", Count: len(msgs)}
	for i, m := range msgs {
		if i == 5 {
			break
		}
		from := m.FromName
		if from == "" {
			from = m.FromAddr
		}
		e.Messages = append(e.Messages, events.Message{ID: m.ID, Account: m.Account, From: from, Subject: m.Subject, Important: m.Important})
	}
	s.hub.Publish(userID, e)
}
