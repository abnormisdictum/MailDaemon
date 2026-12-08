package mailsync

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/abnormisdictum/maildaemon/internal/actions"
	"github.com/abnormisdictum/maildaemon/internal/seal"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

// rulesHook stands in for the rules engine: it records stored messages.
type rulesHook struct{ ids []string }

func TestCompleteBackupFoldersAndStars(t *testing.T) {
	st, sdb := testStore(t)
	ctx := context.Background()
	sealer, _ := seal.New(make([]byte, 32))
	w := New(slog.New(slog.NewTextHandler(io.Discard, nil)), st, &settings.Service{Sealer: sealer})
	w.allowLoopback = true
	var hook rulesHook
	w.OnStored = func(_ context.Context, _ store.MailAccount, ids []string) { hook.ids = append(hook.ids, ids...) }

	inboxMsg := "Subject: in inbox\r\nX-Priority: 1\r\n\r\nhello\r\n"
	archived := "Subject: archived only\r\n\r\nold\r\n"
	fake := newFake(map[int]string{1: inboxMsg})
	fake.boxes["All Mail"] = map[int]string{50: inboxMsg, 51: archived} // Gmail-style: everything again
	fake.flags["All Mail"] = map[int]map[string]bool{50: {}, 51: {}}
	fake.boxes["Trash"] = map[int]string{7: "Subject: binned\r\n\r\nx\r\n"}
	fake.flags["Trash"] = map[int]map[string]bool{7: {`\Flagged`: true}}
	acct := setupAccount(t, st, sealer, fake.serve(t))

	w.syncAccount(ctx, *acct)
	var total, allMail int
	sdb.QueryRow(`SELECT count(*), count(*) FILTER (WHERE b.remote_name = 'All Mail') FROM messages m
		JOIN mailboxes b ON b.id = m.mailbox_id`).Scan(&total, &allMail)
	// inbox + trash + the archived-only message; the All Mail copy of the inbox message is not stored twice.
	if total != 3 || allMail != 1 || len(hook.ids) != 3 {
		var e string
		sdb.QueryRow(`SELECT last_sync_error FROM mail_accounts`).Scan(&e)
		t.Fatalf("stored %d (%d in All Mail), hook saw %d; error %q", total, allMail, len(hook.ids), e)
	}
	var starred bool
	var imp int
	sdb.QueryRow(`SELECT starred FROM messages WHERE subject = 'binned'`).Scan(&starred)
	sdb.QueryRow(`SELECT importance FROM messages WHERE subject = 'in inbox'`).Scan(&imp)
	if !starred || imp != 1 {
		t.Fatalf("starred from \\Flagged: %v, importance from X-Priority: %d", starred, imp)
	}

	// Star in MailDaemon: written back as \Flagged.
	var id string
	sdb.QueryRow(`SELECT id FROM messages WHERE subject = 'in inbox'`).Scan(&id)
	who := actions.Actor{TenantID: acct.TenantID, UserID: acct.UserID}
	if err := st.Tx(ctx, store.UserScope(who.TenantID, who.UserID), func(tx *store.Tx) error {
		_, err := actions.Apply(tx, who, id, actions.Action{Type: "star"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w.syncAccount(ctx, *acct)
	fake.mu.Lock()
	flagged := fake.flags["INBOX"][1][`\Flagged`]
	fake.mu.Unlock()
	if !flagged {
		t.Fatal("star not written back as \\Flagged")
	}
	// Unflagged on the server: the star goes away here too.
	fake.mu.Lock()
	fake.flags["Trash"][7][`\Flagged`] = false
	fake.mu.Unlock()
	w.syncAccount(ctx, *acct)
	sdb.QueryRow(`SELECT starred FROM messages WHERE subject = 'binned'`).Scan(&starred)
	if starred {
		t.Fatal("star removed on the server stayed")
	}

	// Folders: create, create inside, rename (children follow), delete.
	top, err := w.CreateFolder(ctx, acct.ID, "", "Projekt Å")
	if err != nil {
		t.Fatal(err)
	}
	sub, err := w.CreateFolder(ctx, acct.ID, top.ID, "Q1")
	if err != nil {
		t.Fatal(err)
	}
	if top.RemoteName != "Projekt &AMU-" || sub.RemoteName != "Projekt &AMU-/Q1" || sub.Name != "Projekt Å/Q1" {
		t.Fatalf("remote names %q %q, display %q", top.RemoteName, sub.RemoteName, sub.Name)
	}
	if _, err := w.CreateFolder(ctx, acct.ID, "", "a/b"); err == nil {
		t.Fatal("name with the delimiter accepted")
	}
	if err := w.RenameFolder(ctx, top.ID, "Work"); err != nil {
		t.Fatal(err)
	}
	var names []string
	rows, _ := sdb.Query(`SELECT name FROM mailboxes WHERE name LIKE 'Work%' ORDER BY name`)
	for rows.Next() {
		var n string
		rows.Scan(&n)
		names = append(names, n)
	}
	rows.Close()
	fake.mu.Lock()
	_, onServer := fake.boxes["Work/Q1"]
	fake.mu.Unlock()
	if len(names) != 2 || names[1] != "Work/Q1" || !onServer {
		t.Fatalf("after rename: %v (server has Work/Q1: %v)", names, onServer)
	}
	if err := w.DeleteFolder(ctx, top.ID); err != nil {
		t.Fatal(err)
	}
	var left int
	sdb.QueryRow(`SELECT count(*) FROM mailboxes WHERE name LIKE 'Work%'`).Scan(&left)
	fake.mu.Lock()
	_, stillThere := fake.boxes["Work"]
	fake.mu.Unlock()
	if left != 0 || stillThere {
		t.Fatalf("after delete: %d local, on server %v", left, stillThere)
	}
	var inboxID string
	sdb.QueryRow(`SELECT id FROM mailboxes WHERE role = 'inbox'`).Scan(&inboxID)
	if err := w.DeleteFolder(ctx, inboxID); err == nil {
		t.Fatal("inbox deletable")
	}
}
