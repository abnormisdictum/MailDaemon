package mailsync

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/seal"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// New mail in the inbox is announced (to rules and notifications) as soon as
// it is stored, before the other folders are looked at.
func TestInboxIsAnnouncedBeforeTheOtherFolders(t *testing.T) {
	st, sdb := testStore(t)
	ctx := context.Background()
	sealer, _ := seal.New(make([]byte, 32))
	w := New(slog.New(slog.NewTextHandler(io.Discard, nil)), st, &settings.Service{Sealer: sealer})
	w.allowLoopback = true

	// "Archive" sorts before "INBOX", and still must come after it.
	fake := newFake(map[int]string{1: "Subject: in the inbox\r\n\r\nhello\r\n"})
	fake.boxes["Archive"] = map[int]string{5: "Subject: in the archive\r\n\r\nold\r\n"}
	fake.flags["Archive"] = map[int]map[string]bool{5: {}}
	fake.boxes["Trash"] = map[int]string{7: "Subject: binned\r\n\r\nx\r\n"}
	fake.flags["Trash"] = map[int]map[string]bool{7: {}}
	acct := setupAccount(t, st, sealer, fake.serve(t))

	var calls []int // messages in the database at each announcement
	var announced []int
	w.OnStored = func(_ context.Context, _ store.MailAccount, ids []string) {
		var n int
		sdb.QueryRow(`SELECT count(*) FROM messages`).Scan(&n)
		calls, announced = append(calls, n), append(announced, len(ids))
	}
	w.syncAccount(ctx, *acct)

	if len(calls) < 2 || calls[0] != 1 || announced[0] != 1 {
		t.Fatalf("the inbox must be announced first, alone: database counts %v, announced %v", calls, announced)
	}
	total := 0
	for _, n := range announced {
		total += n
	}
	if total != 3 {
		t.Fatalf("every stored message is announced once: %v", announced)
	}
}

func TestBigFoldersFlagsAreNotReadAtEverySync(t *testing.T) {
	w := &Worker{}
	if w.flagsFresh("m", 5000) {
		t.Fatal("never refreshed: must refresh")
	}
	w.flagsAt.Store("m", time.Now())
	if !w.flagsFresh("m", 5000) {
		t.Fatal("a big folder refreshed a moment ago is fresh")
	}
	if w.flagsFresh("m", 100) {
		t.Fatal("a small folder is always refreshed")
	}
	if w.flagsFresh("other", 5000) {
		t.Fatal("another folder is not fresh")
	}
	w.flagsAt.Store("m", time.Now().Add(-bigFolderFlags-time.Second))
	if w.flagsFresh("m", 5000) {
		t.Fatal("after the interval the flags are read again")
	}
}

// The quick path stores and announces a folder's new mail alone: no other
// folder is read, and it gives way to a sync that is running.
func TestFastFolderStoresOnlyThatFolder(t *testing.T) {
	st, sdb := testStore(t)
	ctx := context.Background()
	sealer, _ := seal.New(make([]byte, 32))
	w := New(slog.New(slog.NewTextHandler(io.Discard, nil)), st, &settings.Service{Sealer: sealer})
	w.allowLoopback = true
	fake := newFake(map[int]string{1: "Subject: first\r\n\r\nhello\r\n"})
	fake.boxes["Archive"] = map[int]string{5: "Subject: archived\r\n\r\nold\r\n"}
	fake.flags["Archive"] = map[int]map[string]bool{5: {}}
	acct := setupAccount(t, st, sealer, fake.serve(t))
	w.syncAccount(ctx, *acct) // folders are known, 2 messages stored

	fake.mu.Lock()
	fake.boxes["INBOX"][2] = "Subject: second\r\n\r\nhi\r\n"
	fake.boxes["Archive"][6] = "Subject: later\r\n\r\nx\r\n"
	fake.mu.Unlock()
	var announced int
	w.OnStored = func(_ context.Context, _ store.MailAccount, ids []string) { announced += len(ids) }
	count := func() (n int) { sdb.QueryRow(`SELECT count(*) FROM messages`).Scan(&n); return }

	c, err := w.dialWatch(ctx, acct)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	w.running.Store(acct.ID, struct{}{})
	w.fastFolder(ctx, *acct, c, "INBOX")
	if count() != 2 || announced != 0 {
		t.Fatalf("a running sync owns the account: %d messages, %d announced", count(), announced)
	}
	w.running.Delete(acct.ID)
	w.fastFolder(ctx, *acct, c, "INBOX")
	if count() != 3 || announced != 1 {
		t.Fatalf("only the inbox is read: %d messages, %d announced", count(), announced)
	}
}

// Mail stored but never announced (the server stopped in between) is
// announced at the next start, and only once.
func TestMissedMailIsAnnouncedAtStart(t *testing.T) {
	st, sdb := testStore(t)
	ctx := context.Background()
	sealer, _ := seal.New(make([]byte, 32))
	w := New(slog.New(slog.NewTextHandler(io.Discard, nil)), st, &settings.Service{Sealer: sealer})
	w.allowLoopback = true
	fake := newFake(map[int]string{1: "Subject: first\r\n\r\nhello\r\n"})
	acct := setupAccount(t, st, sealer, fake.serve(t))
	var got int
	w.OnStored = func(_ context.Context, _ store.MailAccount, ids []string) { got += len(ids) }
	w.syncAccount(ctx, *acct)
	var n int
	sdb.QueryRow(`SELECT count(*) FROM messages WHERE announced_at IS NULL`).Scan(&n)
	if n != 0 {
		t.Fatalf("an announced message is marked: %d are not", n)
	}

	sdb.Exec(`UPDATE messages SET announced_at = NULL`) // as if the server stopped before announcing
	got = 0
	w.announceMissed(ctx)
	w.announceMissed(ctx)
	if got != 1 {
		t.Fatalf("announced %d times, want once", got)
	}
}
