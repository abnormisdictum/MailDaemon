// Package events tells signed-in clients, as they are connected, that
// something changed in their mail: new messages, or a change made on another
// device or by a sync. Clients (the desktop app, for one) hold a stream open
// (GET /api/v1/events) and reload what they show when an event arrives.
//
// The hub lives in the server's memory, so it reaches clients connected to
// this server process only. With several server processes behind one address
// a client hears only about changes made in the process it is connected to.
package events

import "sync"

// Message is a new message, as much of it as a notification shows.
type Message struct {
	ID        string `json:"id"`
	Account   string `json:"account"`
	From      string `json:"from"`
	Subject   string `json:"subject"`
	Important bool   `json:"important,omitempty"`
}

// Event is one thing that happened.
type Event struct {
	// Type is "mail" for new messages (Messages is set, Count is how many)
	// and "changed" for anything else: reload what you show.
	Type     string    `json:"type"`
	Count    int       `json:"count,omitempty"`
	Messages []Message `json:"messages,omitempty"`
	// Origin is the session that made the change, so its own client can
	// skip reloading what it already shows.
	Origin string `json:"origin,omitempty"`
}

// Sub is one open stream.
type Sub struct {
	C    chan Event
	user string
	hub  *Hub
}

// Hub hands events to the streams of the users they concern.
type Hub struct {
	mu   sync.Mutex
	subs map[string]map[*Sub]struct{}
}

// buffer is how many events wait for a slow client before it is told to
// reload everything.
const buffer = 32

// Subscribe opens a stream for a user. Call Close when it ends.
func (h *Hub) Subscribe(userID string) *Sub {
	s := &Sub{C: make(chan Event, buffer), user: userID, hub: h}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs == nil {
		h.subs = map[string]map[*Sub]struct{}{}
	}
	if h.subs[userID] == nil {
		h.subs[userID] = map[*Sub]struct{}{}
	}
	h.subs[userID][s] = struct{}{}
	return s
}

// Close ends a stream.
func (s *Sub) Close() {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	delete(s.hub.subs[s.user], s)
	if len(s.hub.subs[s.user]) == 0 {
		delete(s.hub.subs, s.user)
	}
}

// Publish sends an event to every stream of a user. A stream that does not
// keep up loses the events it missed and gets one "changed" in their place.
func (h *Hub) Publish(userID string, e Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs[userID] {
		select {
		case s.C <- e:
		default:
			// Full: drop what is waiting, and say that everything may have changed.
			for len(s.C) > 0 {
				<-s.C
			}
			s.C <- Event{Type: "changed"}
		}
	}
}

// Listeners is how many streams are open (for tests and the log).
func (h *Hub) Listeners() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, m := range h.subs {
		n += len(m)
	}
	return n
}

// Has reports whether a user has a stream open.
func (h *Hub) Has(userID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[userID]) > 0
}
