// Package activity is the board of what the server does in the background:
// mail syncs, indexing, tagging, and the latest errors. Parts of the server
// report to it; admins watch it live through a stream (GET
// /api/v1/admin/activity/stream) that is told when something changed.
//
// The board lives in the server's memory. It is per process, like events.
// A nil *Board is a board that ignores everything, so reporting needs no
// checks.
package activity

import (
	"sort"
	"sync"
	"time"
)

// Status of an item.
const (
	Running = "running"
	Idle    = "idle"
	Failed  = "error"
)

const maxErrors = 30

// Item is one background activity.
type Item struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
	Status string `json:"status"`
	Pct    *int   `json:"pct,omitempty"` // progress, when it is known
	Error  string `json:"error,omitempty"`
	Tenant string `json:"-"` // the organization it belongs to; "" for the whole system
}

// Error is one entry of the latest errors.
type Error struct {
	At     time.Time `json:"at"`
	Where  string    `json:"where"`
	Text   string    `json:"text"`
	Tenant string    `json:"-"`
}

// Snapshot is what a viewer sees at one moment.
type Snapshot struct {
	At     time.Time `json:"at"`
	Items  []Item    `json:"items"`
	Errors []Error   `json:"errors"`
}

// Board holds the items and the latest errors.
type Board struct {
	mu       sync.Mutex
	items    map[string]Item
	errors   []Error // newest last
	watchers map[chan struct{}]struct{}
}

// New creates a board.
func New() *Board {
	return &Board{items: map[string]Item{}, watchers: map[chan struct{}]struct{}{}}
}

// Percent is a progress value for Item.Pct, kept between 0 and 100.
func Percent(done, total int) *int {
	if total <= 0 {
		return nil
	}
	p := min(100, max(0, done*100/total))
	return &p
}

// Set adds or replaces an item. Watchers are told only when it differs.
func (b *Board) Set(it Item) {
	if b == nil {
		return
	}
	b.mu.Lock()
	old, had := b.items[it.ID]
	b.items[it.ID] = it
	if it.Status == Failed && it.Error != "" && (!had || old.Error != it.Error) {
		b.addError(Error{At: time.Now(), Where: it.Name + ", " + it.Detail, Text: it.Error, Tenant: it.Tenant})
	}
	changed := !had || !same(old, it)
	b.mu.Unlock()
	if changed {
		b.notify()
	}
}

func same(a, b Item) bool {
	if (a.Pct == nil) != (b.Pct == nil) || (a.Pct != nil && *a.Pct != *b.Pct) {
		return false
	}
	return a.Name == b.Name && a.Detail == b.Detail && a.Status == b.Status && a.Error == b.Error
}

// Remove drops an item.
func (b *Board) Remove(id string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	_, had := b.items[id]
	delete(b.items, id)
	b.mu.Unlock()
	if had {
		b.notify()
	}
}

// Fail records an error that belongs to no item.
func (b *Board) Fail(tenant, where, text string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.addError(Error{At: time.Now(), Where: where, Text: text, Tenant: tenant})
	b.mu.Unlock()
	b.notify()
}

func (b *Board) addError(e Error) {
	if n := len(b.errors); n > 0 && b.errors[n-1].Where == e.Where && b.errors[n-1].Text == e.Text && b.errors[n-1].Tenant == e.Tenant {
		b.errors[n-1].At = e.At // the same error again
		return
	}
	b.errors = append(b.errors, e)
	if len(b.errors) > maxErrors {
		b.errors = b.errors[len(b.errors)-maxErrors:]
	}
}

// Snapshot returns what a viewer may see: everything when tenant is "" and
// all is true, else the items and errors of that organization.
func (b *Board) Snapshot(tenant string, all bool) Snapshot {
	s := Snapshot{At: time.Now(), Items: []Item{}, Errors: []Error{}}
	if b == nil {
		return s
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if all || it.Tenant == tenant {
			s.Items = append(s.Items, it)
		}
	}
	sort.Slice(s.Items, func(i, j int) bool {
		a, c := s.Items[i], s.Items[j]
		if ra, rc := rank(a.Status), rank(c.Status); ra != rc {
			return ra < rc
		}
		if a.Name != c.Name {
			return a.Name < c.Name
		}
		return a.Detail < c.Detail
	})
	for i := len(b.errors) - 1; i >= 0 && len(s.Errors) < 10; i-- {
		if e := b.errors[i]; all || e.Tenant == tenant {
			s.Errors = append(s.Errors, e)
		}
	}
	return s
}

func rank(status string) int {
	switch status {
	case Failed:
		return 0
	case Running:
		return 1
	}
	return 2
}

// Watch returns a channel that receives (at most one waiting signal) when
// something changed, and a function that ends the watching.
func (b *Board) Watch() (<-chan struct{}, func()) {
	c := make(chan struct{}, 1)
	if b == nil {
		return c, func() {}
	}
	b.mu.Lock()
	b.watchers[c] = struct{}{}
	b.mu.Unlock()
	return c, func() {
		b.mu.Lock()
		delete(b.watchers, c)
		b.mu.Unlock()
	}
}

func (b *Board) notify() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for c := range b.watchers {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}
