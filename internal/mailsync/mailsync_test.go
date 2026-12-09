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
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/mailparse"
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

// fakeIMAP is a small in-memory IMAP server with folders, flags, MOVE,
// UIDPLUS and APPEND.
type fakeIMAP struct {
	mu          sync.Mutex
	uidValidity int
	nextUID     int
	boxes       map[string]map[int]string          // folder -> uid -> raw
	flags       map[string]map[int]map[string]bool // folder -> uid -> flags
	events      map[string]chan string             // folder -> lines announced to a client that is idling there
	noIdle      bool                               // do not announce the IDLE capability
}

// announce sends an untrusted-style update line (such as "* 3 EXISTS") to a
// client idling in folder.
func (f *fakeIMAP) announce(folder, line string) {
	f.mu.Lock()
	ch := f.events[folder]
	if ch == nil {
		ch = make(chan string, 16)
		if f.events == nil {
			f.events = map[string]chan string{}
		}
		f.events[folder] = ch
	}
	f.mu.Unlock()
	ch <- line
}

func newFake(inbox map[int]string) *fakeIMAP {
	f := &fakeIMAP{uidValidity: 1, nextUID: 1000, boxes: map[string]map[int]string{"INBOX": inbox, "Archive": {}, "Sent": {}},
		flags: map[string]map[int]map[string]bool{"INBOX": {}, "Archive": {}, "Sent": {}}}
	for uid := range inbox {
		f.flags["INBOX"][uid] = map[string]bool{`\Seen`: true}
	}
	return f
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

func unquote(s string) string { return strings.Trim(strings.TrimSpace(s), `"`) }

func flagList(m map[string]bool) string {
	var out []string
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	return strings.Join(out, " ")
}

func (f *fakeIMAP) handle(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	fmt.Fprint(c, "* OK ready\r\n")
	box := ""
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		tag, cmd, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		f.mu.Lock()
		msgs := f.boxes[box]
		switch {
		case cmd == "CAPABILITY":
			caps := "IMAP4rev1 MOVE UIDPLUS"
			if !f.noIdle {
				caps += " IDLE"
			}
			fmt.Fprintf(c, "* CAPABILITY %s\r\n%s OK\r\n", caps, tag)
		case cmd == "IDLE":
			if f.events == nil {
				f.events = map[string]chan string{}
			}
			if f.events[box] == nil {
				f.events[box] = make(chan string, 16)
			}
			ch := f.events[box]
			f.mu.Unlock()
			fmt.Fprint(c, "+ idling\r\n")
			done := make(chan struct{})
			go func() {
				for {
					l, err := r.ReadString('\n')
					if err != nil || strings.TrimSpace(l) == "DONE" {
						close(done)
						return
					}
				}
			}()
		wait:
			for {
				select {
				case line := <-ch:
					fmt.Fprintf(c, "%s\r\n", line)
				case <-done:
					break wait
				}
			}
			f.mu.Lock()
			fmt.Fprintf(c, "%s OK idle done\r\n", tag)
		case strings.HasPrefix(cmd, "LOGIN "):
			fmt.Fprintf(c, "%s OK\r\n", tag)
		case strings.HasPrefix(cmd, "LIST "):
			names := []string{}
			for n := range f.boxes {
				names = append(names, n)
			}
			if _, ok := f.boxes["All Mail"]; !ok {
				names = append(names, "All Mail")
			}
			sort.Strings(names)
			for _, n := range names {
				attrs := map[string]string{"Sent": `\Sent`, "All Mail": `\All`}[n]
				fmt.Fprintf(c, "* LIST (%s) \"/\" \"%s\"\r\n", attrs, n)
			}
			fmt.Fprintf(c, "%s OK\r\n", tag)
		case strings.HasPrefix(cmd, "CREATE "):
			name := unquote(strings.TrimPrefix(cmd, "CREATE "))
			if _, ok := f.boxes[name]; ok {
				fmt.Fprintf(c, "%s NO [ALREADYEXISTS] exists\r\n", tag)
				break
			}
			f.boxes[name], f.flags[name] = map[int]string{}, map[int]map[string]bool{}
			fmt.Fprintf(c, "%s OK\r\n", tag)
		case strings.HasPrefix(cmd, "RENAME "):
			parts := strings.Split(strings.TrimPrefix(cmd, "RENAME "), "\" \"")
			from, to := unquote(parts[0]), unquote(parts[1])
			for n := range f.boxes {
				if n == from || strings.HasPrefix(n, from+"/") {
					nn := to + strings.TrimPrefix(n, from)
					f.boxes[nn], f.flags[nn] = f.boxes[n], f.flags[n]
					delete(f.boxes, n)
					delete(f.flags, n)
				}
			}
			fmt.Fprintf(c, "%s OK\r\n", tag)
		case strings.HasPrefix(cmd, "DELETE "):
			name := unquote(strings.TrimPrefix(cmd, "DELETE "))
			delete(f.boxes, name)
			delete(f.flags, name)
			fmt.Fprintf(c, "%s OK\r\n", tag)
		case strings.HasPrefix(cmd, "SUBSCRIBE "), strings.HasPrefix(cmd, "UNSUBSCRIBE "):
			fmt.Fprintf(c, "%s OK\r\n", tag)
		case strings.HasPrefix(cmd, "EXAMINE "), strings.HasPrefix(cmd, "SELECT "):
			_, name, _ := strings.Cut(cmd, " ")
			box = unquote(name)
			fmt.Fprintf(c, "* %d EXISTS\r\n* OK [UIDVALIDITY %d]\r\n%s OK\r\n", len(f.boxes[box]), f.uidValidity, tag)
		case strings.HasPrefix(cmd, "UID SEARCH UID "):
			var from int
			fmt.Sscanf(strings.TrimPrefix(cmd, "UID SEARCH UID "), "%d:*", &from)
			var ids []string
			for uid := range msgs {
				if uid >= from {
					ids = append(ids, fmt.Sprint(uid))
				}
			}
			fmt.Fprintf(c, "* SEARCH %s\r\n%s OK\r\n", strings.Join(ids, " "), tag)
		case strings.HasPrefix(cmd, "UID FETCH ") && strings.Contains(cmd, "RFC822.SIZE"):
			for uid, raw := range msgs {
				fmt.Fprintf(c, "* 1 FETCH (UID %d RFC822.SIZE %d FLAGS (%s) INTERNALDATE \"07-Dec-2026 10:00:00 +0000\")\r\n", uid, len(raw), flagList(f.flags[box][uid]))
			}
			fmt.Fprintf(c, "%s OK\r\n", tag)
		case cmd == "UID FETCH 1:* (UID FLAGS)":
			for uid := range msgs {
				fmt.Fprintf(c, "* 1 FETCH (UID %d FLAGS (%s))\r\n", uid, flagList(f.flags[box][uid]))
			}
			fmt.Fprintf(c, "%s OK\r\n", tag)
		case strings.HasPrefix(cmd, "UID FETCH "):
			var uid int
			fmt.Sscanf(strings.TrimPrefix(cmd, "UID FETCH "), "%d", &uid)
			raw := msgs[uid]
			fmt.Fprintf(c, "* 1 FETCH (UID %d BODY[] {%d}\r\n%s)\r\n%s OK\r\n", uid, len(raw), raw, tag)
		case strings.HasPrefix(cmd, "UID STORE "):
			var uid int
			var op, flag string
			fmt.Sscanf(strings.TrimPrefix(cmd, "UID STORE "), "%d %s (%s", &uid, &op, &flag)
			flag = strings.TrimSuffix(flag, ")")
			if f.flags[box][uid] == nil {
				f.flags[box][uid] = map[string]bool{}
			}
			f.flags[box][uid][flag] = strings.HasPrefix(op, "+")
			fmt.Fprintf(c, "%s OK\r\n", tag)
		case strings.HasPrefix(cmd, "UID EXPUNGE "):
			var uid int
			fmt.Sscanf(strings.TrimPrefix(cmd, "UID EXPUNGE "), "%d", &uid)
			if f.flags[box][uid]["\\Deleted"] {
				delete(f.boxes[box], uid)
			}
			fmt.Fprintf(c, "%s OK\r\n", tag)
		case strings.HasPrefix(cmd, "UID MOVE "):
			var uid int
			fmt.Sscanf(strings.TrimPrefix(cmd, "UID MOVE "), "%d", &uid)
			target := unquote(cmd[strings.Index(cmd, " \"")+1:])
			f.nextUID++
			f.boxes[target][f.nextUID] = msgs[uid]
			f.flags[target][f.nextUID] = f.flags[box][uid]
			delete(f.boxes[box], uid)
			fmt.Fprintf(c, "* OK [COPYUID %d %d %d] moved\r\n%s OK\r\n", f.uidValidity, uid, f.nextUID, tag)
		case strings.HasPrefix(cmd, "APPEND "):
			var n int
			fmt.Sscanf(cmd[strings.LastIndex(cmd, "{"):], "{%d}", &n)
			target := unquote(strings.Fields(cmd)[1])
			fmt.Fprint(c, "+ go\r\n")
			data := make([]byte, n)
			io.ReadFull(r, data)
			r.ReadString('\n')
			f.nextUID++
			f.boxes[target][f.nextUID] = string(data)
			f.flags[target][f.nextUID] = map[string]bool{`\Seen`: true}
			fmt.Fprintf(c, "%s OK [APPENDUID %d %d] appended\r\n", tag, f.uidValidity, f.nextUID)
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

	fake := newFake(map[int]string{1: awkward, 2: "Subject: plain\r\n\r\nhello\r\n"})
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
	fake.boxes["INBOX"] = map[int]string{101: awkward, 102: "Subject: plain\r\n\r\nhello\r\n", 103: "Subject: new\r\n\r\nnew\r\n"}
	fake.mu.Unlock()
	w.syncAccount(ctx, *acct)
	if m2, h2 := count(); m2 != 3 || h2 <= h1 {
		t.Fatalf("after UIDVALIDITY change: %d messages, %d headers", m2, h2)
	}

	// Mail is private: another user of the same organization, even its
	// administrator, sees none of it.
	err = st.Tx(ctx, store.UserScope(acct.TenantID, otherUser), func(tx *store.Tx) error {
		list, _, err := tx.ListMessages(acct.UserID, store.ListOptions{})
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

// setupAccount creates a tenant, a user and an IMAP account for port.
func setupAccount(t *testing.T, st *store.Store, sealer *seal.Sealer, port int) *store.MailAccount {
	t.Helper()
	var acct *store.MailAccount
	err := st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error {
		tn, err := tx.CreateTenant("W")
		if err != nil {
			return err
		}
		u := store.User{TenantID: tn.ID, Email: "w@t.test", Name: "W", Role: store.RoleUser, PasswordHash: "x"}
		if err := tx.CreateUser(&u); err != nil {
			return err
		}
		id := store.NewID()
		pw, _ := sealer.Seal("secret", PasswordContext(id, "in"))
		acct = &store.MailAccount{ID: id, TenantID: tn.ID, UserID: u.ID, Name: "W", Email: "w@t.test",
			InProtocol: "imap", InHost: "127.0.0.1", InPort: port, InSecurity: "none", InUsername: "w",
			InPassword: pw, SMTPHost: "127.0.0.1", SMTPPort: 25, SMTPSecurity: "none", SyncEnabled: true,
			SyncIntervalMinutes: 5, AuthMethod: "password"}
		return tx.CreateMailAccount(acct)
	})
	if err != nil {
		t.Fatal(err)
	}
	return acct
}

func TestWriteBack(t *testing.T) {
	st, sdb := testStore(t)
	ctx := context.Background()
	sealer, _ := seal.New(make([]byte, 32))
	w := New(slog.New(slog.NewTextHandler(io.Discard, nil)), st, &settings.Service{Sealer: sealer})
	w.allowLoopback = true

	keep := "Subject: keep\r\n\r\nkeep me\r\n"
	gone := "Subject: gone\r\n\r\ndelete me\r\n"
	mover := "Subject: move\r\n\r\nmove me\r\n"
	fake := newFake(map[int]string{1: keep, 2: gone, 3: mover})
	acct := setupAccount(t, st, sealer, fake.serve(t))
	scope := store.UserScope(acct.TenantID, acct.UserID)

	sync := func() {
		t.Helper()
		var a *store.MailAccount
		st.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) { a, err = tx.MailAccountByID(acct.ID); return err })
		w.syncAccount(ctx, *a)
		var pending int
		var lastErr string
		sdb.QueryRow(`SELECT count(*), coalesce(max(last_error), '') FROM mail_ops`).Scan(&pending, &lastErr)
		if pending != 0 {
			t.Fatalf("%d change(s) not applied: %s", pending, lastErr)
		}
	}
	idOf := func(subject string) string {
		var id string
		sdb.QueryRow(`SELECT id FROM messages WHERE subject = $1`, subject).Scan(&id)
		return id
	}
	inServer := func(box, raw string) bool {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		for _, v := range fake.boxes[box] {
			if v == raw {
				return true
			}
		}
		return false
	}
	queue := func(fn func(tx *store.Tx, ref *store.MessageRef) error, subject string) {
		t.Helper()
		if err := st.Tx(ctx, scope, func(tx *store.Tx) error {
			ref, err := tx.MessageRef(idOf(subject))
			if err != nil {
				return err
			}
			return fn(tx, ref)
		}); err != nil {
			t.Fatal(err)
		}
	}
	op := func(ref *store.MessageRef, kind string) store.MailOp {
		return store.MailOp{TenantID: acct.TenantID, UserID: acct.UserID, AccountID: acct.ID, Kind: kind,
			MessageID: ref.ID, Mailbox: ref.RemoteName, RemoteUID: ref.RemoteUID}
	}

	sync()

	// Read state: MailDaemon -> server.
	queue(func(tx *store.Tx, ref *store.MessageRef) error {
		if err := tx.SetSeen(ref.ID, false); err != nil {
			return err
		}
		return tx.QueueOp(op(ref, "unseen"))
	}, "keep")
	sync()
	fake.mu.Lock()
	seenOnServer := fake.flags["INBOX"][1][`\Seen`]
	fake.mu.Unlock()
	if seenOnServer {
		t.Fatal("unread was not written to the server")
	}

	// Read state: server -> MailDaemon.
	fake.mu.Lock()
	fake.flags["INBOX"][1][`\Seen`] = true
	fake.mu.Unlock()
	sync()
	var seen bool
	sdb.QueryRow(`SELECT seen FROM messages WHERE subject = 'keep'`).Scan(&seen)
	if !seen {
		t.Fatal("read state from the server was not applied")
	}

	// Delete from MailDaemon only: stays on the server, never downloaded again.
	queue(func(tx *store.Tx, ref *store.MessageRef) error {
		return tx.DeleteMessage(ref, acct.TenantID, acct.UserID)
	}, "keep")
	sync()
	if idOf("keep") != "" || !inServer("INBOX", keep) {
		t.Fatal("local-only delete: message must be gone locally and kept on the server")
	}

	// Delete from the server too.
	queue(func(tx *store.Tx, ref *store.MessageRef) error {
		if err := tx.DeleteMessage(ref, acct.TenantID, acct.UserID); err != nil {
			return err
		}
		o := op(ref, "delete")
		o.MessageID = ""
		return tx.QueueOp(o)
	}, "gone")
	sync()
	if idOf("gone") != "" || inServer("INBOX", gone) {
		t.Fatal("server delete: message must be gone locally and on the server")
	}

	// Move to another folder: the new UID is recorded and no duplicate appears.
	var archiveID string
	sdb.QueryRow(`SELECT id FROM mailboxes WHERE remote_name = 'Archive'`).Scan(&archiveID)
	queue(func(tx *store.Tx, ref *store.MessageRef) error {
		if err := tx.MoveMessage(ref.ID, archiveID); err != nil {
			return err
		}
		o := op(ref, "move")
		o.Target = "Archive"
		return tx.QueueOp(o)
	}, "move")
	sync()
	sync()
	var moved int
	var movedUID sql.NullInt64
	sdb.QueryRow(`SELECT count(*), max(remote_uid) FROM messages WHERE subject = 'move' AND mailbox_id = $1`, archiveID).Scan(&moved, &movedUID)
	if moved != 1 || !movedUID.Valid || !inServer("Archive", mover) || inServer("INBOX", mover) {
		t.Fatalf("move: %d local copies (uid %v)", moved, movedUID)
	}

	// Upload a sent message to the server's Sent folder.
	var sentID string
	sdb.QueryRow(`SELECT id FROM mailboxes WHERE remote_name = 'Sent'`).Scan(&sentID)
	sent := "Subject: sent\r\n\r\nsent from MailDaemon\r\n"
	if err := st.Tx(ctx, scope, func(tx *store.Tx) error {
		id, err := tx.StoreMessage(store.NewMessage{TenantID: acct.TenantID, UserID: acct.UserID, AccountID: acct.ID,
			MailboxID: sentID, Seen: true}, mailparse.Parse([]byte(sent)))
		if err != nil {
			return err
		}
		return tx.QueueOp(store.MailOp{TenantID: acct.TenantID, UserID: acct.UserID, AccountID: acct.ID,
			Kind: "append", MessageID: id, Mailbox: "Sent", Raw: []byte(sent)})
	}); err != nil {
		t.Fatal(err)
	}
	sync()
	sync()
	var copies int
	sdb.QueryRow(`SELECT count(*) FROM messages WHERE subject = 'sent' AND remote_uid IS NOT NULL`).Scan(&copies)
	if copies != 1 || !inServer("Sent", sent) {
		t.Fatalf("append: %d local copies with a UID", copies)
	}

	// After a UIDVALIDITY reset, the message deleted only in MailDaemon still stays deleted.
	fake.mu.Lock()
	fake.uidValidity = 9
	fake.mu.Unlock()
	sync()
	if idOf("keep") != "" {
		t.Fatal("a message deleted in MailDaemon was downloaded again after a UIDVALIDITY reset")
	}
}

// TestQuickRetries checks that changes that cannot reach the server are
// retried by themselves, 5 times every 3 seconds, then with backoff.
func TestQuickRetries(t *testing.T) {
	st, sdb := testStore(t)
	sealer, _ := seal.New(make([]byte, 32))
	w := New(slog.New(slog.NewTextHandler(io.Discard, nil)), st, &settings.Service{Sealer: sealer})
	w.allowLoopback = true
	// A port nobody listens on.
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	acct := setupAccount(t, st, sealer, port)
	if err := st.Tx(context.Background(), store.UserScope(acct.TenantID, acct.UserID), func(tx *store.Tx) error {
		return tx.QueueOp(store.MailOp{TenantID: acct.TenantID, UserID: acct.UserID, AccountID: acct.ID, Kind: "delete", Mailbox: "INBOX", RemoteUID: ptr(int64(7))})
	}); err != nil {
		t.Fatal(err)
	}
	state := func() (attempts int, wait time.Duration, lastErr string) {
		t.Helper()
		var secs float64
		sdb.QueryRow(`SELECT attempts, extract(epoch FROM next_attempt_at - now()), last_error FROM mail_ops`).Scan(&attempts, &secs, &lastErr)
		return attempts, time.Duration(secs * float64(time.Second)), lastErr
	}

	// The worker tries on its own and again 3 seconds later, without a kick.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	deadline := time.Now().Add(12 * time.Second)
	for {
		if n, _, _ := state(); n >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the change was not retried by itself")
		}
		time.Sleep(200 * time.Millisecond)
	}
	cancel()
	<-done
	n, wait, lastErr := state()
	if n > 5 || wait > 4*time.Second || !strings.Contains(lastErr, "IMAP") {
		t.Fatalf("after %d attempts: next in %v (%s)", n, wait, lastErr)
	}

	// After 5 quick retries (6 failures), it waits a minute, then longer.
	sync := func() {
		sdb.Exec(`UPDATE mail_ops SET next_attempt_at = now()`)
		var a *store.MailAccount
		st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) (err error) { a, err = tx.MailAccountByID(acct.ID); return err })
		w.syncAccount(context.Background(), *a)
	}
	for n < store.FastRetries {
		sync()
		n, wait, _ = state()
		if n <= store.FastRetries && wait > 4*time.Second {
			t.Fatalf("attempt %d: next in %v, want 3 s", n, wait)
		}
	}
	sync()
	if n, wait, _ = state(); n != store.FastRetries+1 || wait < 50*time.Second || wait > 70*time.Second {
		t.Fatalf("after the quick retries: attempt %d, next in %v", n, wait)
	}
	sync()
	if n, wait, _ = state(); wait < 110*time.Second || wait > 130*time.Second {
		t.Fatalf("backoff: attempt %d, next in %v", n, wait)
	}

	// Retry now starts the quick retries again.
	st.Tx(context.Background(), store.SystemScope(), func(tx *store.Tx) error { return tx.RetryOps(acct.ID) })
	if n, wait, _ = state(); n != 0 || wait > time.Second {
		t.Fatalf("retry now: attempt %d, next in %v", n, wait)
	}
}

func ptr[T any](v T) *T { return &v }

func TestMicrosoftAdvice(t *testing.T) {
	notConnected := errors.New("sign-in failed: server said NO: User is authenticated but not connected.")
	if a := microsoftAdvice("pat@outlook.com", []string{"pat@outlook.com"}, true, notConnected); !strings.Contains(a, "accepted the sign-in") || !strings.Contains(a, "Let devices and apps use IMAP") {
		t.Fatalf("same account: %s", a)
	}
	if a := microsoftAdvice("pat@outlook.com", []string{"kim@outlook.com"}, false, notConnected); !strings.Contains(a, "sign-in is for kim@outlook.com, not pat@outlook.com") || !strings.Contains(a, "private browser window") {
		t.Fatalf("other account: %s", a)
	}
}
