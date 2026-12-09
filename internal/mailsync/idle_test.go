package mailsync

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/seal"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

func TestIdleDeliversAtOnce(t *testing.T) {
	st, sdb := testStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sealer, _ := seal.New(make([]byte, 32))
	w := New(slog.New(slog.NewTextHandler(io.Discard, nil)), st, &settings.Service{Sealer: sealer})
	w.allowLoopback = true

	fake := newFake(map[int]string{1: "Subject: first\r\n\r\nhello\r\n"})
	port := fake.serve(t)
	err := st.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		tn, err := tx.CreateTenant("T")
		if err != nil {
			return err
		}
		u := store.User{TenantID: tn.ID, Email: "u@t.test", Name: "U", Role: store.RoleUser, PasswordHash: "x"}
		if err := tx.CreateUser(&u); err != nil {
			return err
		}
		id := store.NewID()
		pw, _ := sealer.Seal("secret", PasswordContext(id, "in"))
		return tx.CreateMailAccount(&store.MailAccount{ID: id, TenantID: tn.ID, UserID: u.ID, Name: "Test", Email: "u@t.test",
			InProtocol: "imap", InHost: "127.0.0.1", InPort: port, InSecurity: "none", InUsername: "u",
			InPassword: pw, SMTPHost: "127.0.0.1", SMTPPort: 25, SMTPSecurity: "none", SyncEnabled: true,
			SyncIntervalMinutes: 1440}) // the schedule would not come for a day
	})
	if err != nil {
		t.Fatal(err)
	}
	var accountID string
	sdb.QueryRow(`SELECT id FROM mail_accounts`).Scan(&accountID)

	count := func() (n int) { sdb.QueryRow(`SELECT count(*) FROM messages`).Scan(&n); return }
	until := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; i < 200; i++ {
			if ok() {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s (status %q)", what, w.IdleStatus(accountID))
	}

	go w.Run(ctx)
	until("the first sync", func() bool { return count() == 1 })
	until("the inbox to be watched", func() bool { return strings.HasPrefix(w.IdleStatus(accountID), "Instant: watching the inbox") })

	// New mail in the inbox arrives without waiting for the schedule.
	fake.mu.Lock()
	fake.boxes["INBOX"][2] = "Subject: second\r\n\r\nhi\r\n"
	fake.mu.Unlock()
	fake.announce("INBOX", "* 2 EXISTS")
	until("the second message", func() bool { return count() == 2 })

	// Every-folder mode watches the other folders too (not All Mail).
	sdb.Exec(`UPDATE mail_accounts SET idle_mode = 'all'`)
	w.Kick()
	until("every folder to be watched", func() bool { return strings.HasPrefix(w.IdleStatus(accountID), "Instant: watching 3 of 3 folders") })
	fake.mu.Lock()
	fake.boxes["Archive"][7] = "Subject: archived\r\n\r\nx\r\n"
	fake.mu.Unlock()
	fake.announce("Archive", "* 1 EXISTS")
	until("the message in another folder", func() bool { return count() == 3 })

	// Off stops watching.
	sdb.Exec(`UPDATE mail_accounts SET idle_mode = 'off'`)
	w.Kick()
	until("watching to stop", func() bool { return w.IdleStatus(accountID) == "" })
}

func TestIdleNeedsServerSupport(t *testing.T) {
	st, sdb := testStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sealer, _ := seal.New(make([]byte, 32))
	w := New(slog.New(slog.NewTextHandler(io.Discard, nil)), st, &settings.Service{Sealer: sealer})
	w.allowLoopback = true
	fake := newFake(map[int]string{})
	fake.noIdle = true
	port := fake.serve(t)
	var id string
	if err := st.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		tn, _ := tx.CreateTenant("T")
		u := store.User{TenantID: tn.ID, Email: "u@t.test", Name: "U", Role: store.RoleUser, PasswordHash: "x"}
		if err := tx.CreateUser(&u); err != nil {
			return err
		}
		id = store.NewID()
		pw, _ := sealer.Seal("secret", PasswordContext(id, "in"))
		return tx.CreateMailAccount(&store.MailAccount{ID: id, TenantID: tn.ID, UserID: u.ID, Name: "Test", Email: "u@t.test",
			InProtocol: "imap", InHost: "127.0.0.1", InPort: port, InSecurity: "none", InUsername: "u",
			InPassword: pw, SMTPHost: "127.0.0.1", SMTPPort: 25, SMTPSecurity: "none", SyncEnabled: true, SyncIntervalMinutes: 5})
	}); err != nil {
		t.Fatal(err)
	}
	_ = sdb
	go w.Run(ctx)
	for i := 0; i < 100; i++ {
		if strings.Contains(w.IdleStatus(id), "does not support IDLE") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("status %q", w.IdleStatus(id))
}
