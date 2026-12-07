package mailsync

// Integration test: syncs from a fake IMAP server into a real PostgreSQL
// database and checks that every byte and every header is stored. Requires
// TEST_DATABASE_URL (a superuser URL); skipped otherwise.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/abnormisdictum/maildaemon/internal/seal"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

func testStore(t *testing.T) (*store.Store, *sql.DB) {
	admin := os.Getenv("TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	adb, err := sql.Open("postgres", admin)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { adb.Close() })
	b := make([]byte, 4)
	rand.Read(b)
	name := "md_sync_" + hex.EncodeToString(b)
	if _, err := adb.Exec(`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'md_test_app') THEN
		CREATE ROLE md_test_app LOGIN NOSUPERUSER PASSWORD 'md_test_app'; END IF; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := adb.Exec(`CREATE DATABASE ` + name + ` OWNER md_test_app`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { adb.Exec(`DROP DATABASE ` + name + ` WITH (FORCE)`) })
	u, _ := url.Parse(admin)
	u.User = url.UserPassword("md_test_app", "md_test_app")
	u.Path = "/" + name
	st, err := store.Open(context.Background(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("postgres", "")
	if pw, ok := mustURL(admin).User.Password(); ok {
		u.User = url.UserPassword(mustURL(admin).User.Username(), pw)
	} else {
		u.User = url.User(mustURL(admin).User.Username())
	}
	sdb, _ := sql.Open("postgres", u.String()) // superuser view of the test database
	t.Cleanup(func() { sdb.Close() })
	return st, sdb
}

func mustURL(s string) *url.URL { u, _ := url.Parse(s); return u }

// fakeIMAP serves messages (uid -> raw) under a UIDVALIDITY.
type fakeIMAP struct {
	mu          sync.Mutex
	uidValidity int
	messages    map[int]string
}

func (f *fakeIMAP) serve(t *testing.T) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.handle(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func (f *fakeIMAP) handle(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	fmt.Fprint(c, "* OK ready\r\n")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		tag, cmd, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		f.mu.Lock()
		switch {
		case cmd == "CAPABILITY":
			fmt.Fprintf(c, "* CAPABILITY IMAP4rev1\r\n%s OK\r\n", tag)
		case strings.HasPrefix(cmd, "LOGIN "):
			fmt.Fprintf(c, "%s OK\r\n", tag)
		case strings.HasPrefix(cmd, "LIST "):
			fmt.Fprintf(c, "* LIST () \"/\" INBOX\r\n* LIST (\\All) \"/\" \"All Mail\"\r\n%s OK\r\n", tag)
		case strings.HasPrefix(cmd, "EXAMINE "):
			fmt.Fprintf(c, "* %d EXISTS\r\n* OK [UIDVALIDITY %d]\r\n%s OK\r\n", len(f.messages), f.uidValidity, tag)
		case strings.HasPrefix(cmd, "UID SEARCH UID "):
			var from int
			fmt.Sscanf(strings.TrimPrefix(cmd, "UID SEARCH UID "), "%d:*", &from)
			var ids []string
			for uid := range f.messages {
				if uid >= from {
					ids = append(ids, fmt.Sprint(uid))
				}
			}
			fmt.Fprintf(c, "* SEARCH %s\r\n%s OK\r\n", strings.Join(ids, " "), tag)
		case strings.HasPrefix(cmd, "UID FETCH ") && strings.Contains(cmd, "RFC822.SIZE"):
			for uid, raw := range f.messages {
				fmt.Fprintf(c, "* %d FETCH (UID %d RFC822.SIZE %d FLAGS (\\Seen) INTERNALDATE \"07-Dec-2026 10:00:00 +0000\")\r\n", uid, uid, len(raw))
			}
			fmt.Fprintf(c, "%s OK\r\n", tag)
		case strings.HasPrefix(cmd, "UID FETCH "):
			var uid int
			fmt.Sscanf(strings.TrimPrefix(cmd, "UID FETCH "), "%d", &uid)
			raw := f.messages[uid]
			fmt.Fprintf(c, "* %d FETCH (UID %d BODY[] {%d}\r\n%s)\r\n%s OK\r\n", uid, uid, len(raw), raw, tag)
		case cmd == "LOGOUT":
			fmt.Fprintf(c, "* BYE\r\n%s OK\r\n", tag)
			f.mu.Unlock()
			return
		default:
			fmt.Fprintf(c, "%s BAD %q\r\n", tag, cmd)
		}
		f.mu.Unlock()
	}
}

const awkward = "Received: from a\r\n\tby b\r\n" +
	"Subject: =?utf-8?q?R=C3=A4kning?= \xff\x00raw\r\n" +
	"X-Dup: 1\r\nX-Dup: 2\r\n" +
	"Content-Type: multipart/mixed; boundary=zz\r\n\r\n" +
	"--zz\r\nContent-Type: text/plain; charset=koi8-r\r\n\r\n\xf0\xd2\xc9\r\n" +
	"--zz\r\nContent-Type: application/octet-stream\r\nContent-Disposition: attachment; filename=\"a.bin\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n\r\nAAECAwT/\r\n--zz--\r\n"

func TestSyncStoresEverything(t *testing.T) {
	st, sdb := testStore(t)
	ctx := context.Background()
	sealer, _ := seal.New(make([]byte, 32))
	set := &settings.Service{Sealer: sealer}
	w := New(slog.New(slog.NewTextHandler(io.Discard, nil)), st, set)
	w.allowLoopback = true

	fake := &fakeIMAP{uidValidity: 1, messages: map[int]string{1: awkward, 2: "Subject: plain\r\n\r\nhello\r\n"}}
	port := fake.serve(t)

	var acct *store.MailAccount
	var otherUser string
	err := st.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		tn, err := tx.CreateTenant("T")
		if err != nil {
			return err
		}
		u := store.User{TenantID: tn.ID, Email: "u@t.test", Name: "U", Role: store.RoleUser, PasswordHash: "x"}
		if err := tx.CreateUser(&u); err != nil {
			return err
		}
		o := store.User{TenantID: tn.ID, Email: "o@t.test", Name: "O", Role: store.RoleTenantAdmin, PasswordHash: "x"}
		if err := tx.CreateUser(&o); err != nil {
			return err
		}
		otherUser = o.ID
		id := store.NewID()
		pw, _ := sealer.Seal("secret", PasswordContext(id, "in"))
		acct = &store.MailAccount{ID: id, TenantID: tn.ID, UserID: u.ID, Name: "Test", Email: "u@t.test",
			InProtocol: "imap", InHost: "127.0.0.1", InPort: port, InSecurity: "none", InUsername: "u",
			InPassword: pw, SMTPHost: "127.0.0.1", SMTPPort: 25, SMTPSecurity: "none", SyncEnabled: true, SyncIntervalMinutes: 5}
		return tx.CreateMailAccount(acct)
	})
	if err != nil {
		t.Fatal(err)
	}

	count := func() (msgs, headers int) {
		sdb.QueryRow(`SELECT (SELECT count(*) FROM messages), (SELECT count(*) FROM message_headers)`).Scan(&msgs, &headers)
		return
	}

	w.syncAccount(ctx, *acct)
	if msgs, _ := count(); msgs != 2 {
		var e string
		sdb.QueryRow(`SELECT last_sync_error FROM mail_accounts`).Scan(&e)
		t.Fatalf("stored %d messages, want 2 (error: %s)", msgs, e)
	}

	// The raw bytes are stored exactly, and the raw headers reproduce the header section.
	var raw []byte
	var errs []byte
	sdb.QueryRow(`SELECT raw, array_to_string(parse_errors, '|') FROM messages WHERE remote_uid = 1`).Scan(&raw, &errs)
	if !bytes.Equal(raw, []byte(awkward)) {
		t.Fatal("raw bytes differ")
	}
	var hdrRaw []byte
	sdb.QueryRow(`SELECT string_agg(h.raw, ''::bytea ORDER BY h.position) FROM message_headers h
		JOIN message_parts p ON p.id = h.part_id JOIN messages m ON m.id = p.message_id
		WHERE m.remote_uid = 1 AND p.path = ''`).Scan(&hdrRaw)
	if !bytes.HasPrefix(raw, hdrRaw) || len(hdrRaw) < 80 {
		t.Fatalf("raw headers do not reproduce the header section: %q", hdrRaw)
	}
	var dupes int
	sdb.QueryRow(`SELECT count(*) FROM message_headers WHERE name = 'X-Dup'`).Scan(&dupes)
	if dupes != 2 {
		t.Fatalf("duplicate headers: %d", dupes)
	}
	var att []byte
	var fname string
	sdb.QueryRow(`SELECT content, filename FROM message_parts WHERE disposition = 'attachment'`).Scan(&att, &fname)
	if !bytes.Equal(att, []byte{0, 1, 2, 3, 4, 0xff}) || fname != "a.bin" {
		t.Fatalf("attachment %v %q", att, fname)
	}
	if !strings.Contains(string(errs), "koi8-r") {
		t.Fatalf("charset problem not recorded: %s", errs)
	}

	// Syncing again stores nothing new.
	w.syncAccount(ctx, *acct)
	m1, h1 := count()
	if m1 != 2 {
		t.Fatalf("resync duplicated: %d", m1)
	}

	// After a UIDVALIDITY change the same messages are matched, not duplicated.
	fake.mu.Lock()
	fake.uidValidity = 2
	fake.messages = map[int]string{101: awkward, 102: "Subject: plain\r\n\r\nhello\r\n", 103: "Subject: new\r\n\r\nnew\r\n"}
	fake.mu.Unlock()
	w.syncAccount(ctx, *acct)
	if m2, h2 := count(); m2 != 3 || h2 <= h1 {
		t.Fatalf("after UIDVALIDITY change: %d messages, %d headers", m2, h2)
	}

	// Mail is private: another user of the same organization, even its
	// administrator, sees none of it.
	err = st.Tx(ctx, store.UserScope(acct.TenantID, otherUser), func(tx *store.Tx) error {
		list, err := tx.ListMessages(acct.UserID, "", "", nil, "", 50)
		if err != nil {
			return err
		}
		if len(list) != 0 {
			return fmt.Errorf("other user sees %d messages", len(list))
		}
		_, err = tx.MessageByID(func() string { var id string; sdb.QueryRow(`SELECT id FROM messages LIMIT 1`).Scan(&id); return id }())
		if err != store.ErrNotFound {
			return fmt.Errorf("other user can open a message: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = st.Tx(ctx, store.TenantScope(acct.TenantID), func(tx *store.Tx) error {
		accts, err := tx.ListMailAccounts(acct.UserID)
		if err != nil {
			return err
		}
		if len(accts) != 0 {
			return fmt.Errorf("tenant scope sees mail accounts")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
