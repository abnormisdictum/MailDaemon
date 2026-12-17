package activity

import (
	"fmt"
	"testing"
	"time"
)

func TestOrganizationsSeeOnlyTheirOwn(t *testing.T) {
	b := New()
	b.Set(Item{ID: "1", Name: "Mail sync", Status: Running, Tenant: "a"})
	b.Set(Item{ID: "2", Name: "Mail sync", Status: Failed, Error: "boom", Tenant: "b"})
	b.Set(Item{ID: "3", Name: "Search index", Status: Idle})
	if n := len(b.Snapshot("a", false).Items); n != 1 {
		t.Fatalf("an organization sees its own items only: %d", n)
	}
	s := b.Snapshot("", true)
	if len(s.Items) != 3 || s.Items[0].ID != "2" {
		t.Fatalf("the system sees all, errors first: %+v", s.Items)
	}
	if len(b.Snapshot("a", false).Errors) != 0 || len(b.Snapshot("b", false).Errors) != 1 {
		t.Fatal("errors follow the organization")
	}
}

func TestWatchersAreToldOnlyOfChanges(t *testing.T) {
	b := New()
	c, stop := b.Watch()
	defer stop()
	b.Set(Item{ID: "1", Name: "x", Status: Running})
	<-c
	b.Set(Item{ID: "1", Name: "x", Status: Running}) // the same again
	select {
	case <-c:
		t.Fatal("no change, no signal")
	case <-time.After(20 * time.Millisecond):
	}
	p := 5
	b.Set(Item{ID: "1", Name: "x", Status: Running, Pct: &p})
	<-c
}

func TestAnErrorIsKeptOnceAndTheListIsBounded(t *testing.T) {
	b := New()
	for i := 0; i < 5; i++ {
		b.Set(Item{ID: "1", Name: "Mail sync", Detail: "a@x", Status: Failed, Error: "same"})
	}
	if n := len(b.Snapshot("", true).Errors); n != 1 {
		t.Fatalf("the same error again is not a new one: %d", n)
	}
	for i := 0; i < 100; i++ {
		b.Fail("", "w", fmt.Sprint(i))
	}
	b.mu.Lock()
	n := len(b.errors)
	b.mu.Unlock()
	if n != maxErrors {
		t.Fatalf("kept %d", n)
	}
}

func TestNilBoardIgnoresEverything(t *testing.T) {
	var b *Board
	b.Set(Item{ID: "1"})
	b.Remove("1")
	b.Fail("", "w", "e")
	if len(b.Snapshot("", true).Items) != 0 {
		t.Fatal("nil board is empty")
	}
}
