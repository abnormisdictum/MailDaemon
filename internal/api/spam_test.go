package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/actions"
	"github.com/abnormisdictum/maildaemon/internal/mailparse"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/spamfilter"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

type spamTest struct {
	*orgMail
	t      *testing.T
	junk   store.Mailbox
	filter *spamfilter.Filter
	uid    int64
}

func setupSpam(t *testing.T) *spamTest {
	o := setupOrgMail(t)
	s := &spamTest{orgMail: o, t: t, uid: 500}
	s.junk = store.Mailbox{AccountID: o.work.ID, RemoteName: "Spam", Name: "Spam", Attributes: []string{}} // no \Junk from this server
	s.tx(func(tx *store.Tx) error { return tx.UpsertMailbox(o.tn.ID, o.me.ID, &s.junk) })
	s.filter = spamfilter.New(slog.New(slog.NewTextHandler(io.Discard, nil)), o.st, lastServer.settings, nil)
	return s
}

func (s *spamTest) tx(f func(tx *store.Tx) error) {
	s.t.Helper()
	if err := s.st.Tx(context.Background(), store.SystemScope(), f); err != nil {
		s.t.Fatal(err)
	}
}

func (s *spamTest) add(box store.Mailbox, from, subject, body, headers string, age time.Duration) string {
	s.t.Helper()
	s.uid++
	uid, uidl, when := s.uid, fmt.Sprint(s.uid), time.Now().Add(-age)
	n := store.NewMessage{TenantID: s.tn.ID, UserID: s.me.ID, AccountID: box.AccountID, MailboxID: box.ID, RemoteUID: &uid, InternalDate: &when}
	var id string
	s.tx(func(tx *store.Tx) (err error) {
		if a, err := tx.MailAccountByID(box.AccountID); err != nil {
			return err
		} else if a.InProtocol == "pop3" {
			n.RemoteUID, n.POP3UIDL = nil, &uidl
		}
		id, err = tx.StoreMessage(n, mailparse.Parse([]byte(fmt.Sprintf("%sFrom: %s\r\nTo: Work@x.test\r\nMessage-ID: <%d@x>\r\nSubject: %s\r\nDate: %s\r\n\r\n%s\r\n",
			headers, from, s.uid, subject, when.Format(time.RFC1123Z), body))))
		return err
	})
	return id
}

// arrive runs the filter on new mail and returns what it let through.
func (s *spamTest) arrive(ids ...string) string {
	out := make(chan []string, 2)
	s.filter.Process(context.Background(), actions.Actor{TenantID: s.tn.ID, UserID: s.me.ID}, ids,
		func(_ context.Context, ids []string) { out <- ids })
	return strings.Join(<-out, ",")
}

func (s *spamTest) get(id string) store.MessageDetail {
	s.t.Helper()
	var m store.MessageDetail
	s.user.expect(200, "GET", "/mail/messages/"+id, nil, &m)
	return m
}

func (s *spamTest) mark(typ string, ids ...string) {
	s.t.Helper()
	var r bulkResult
	s.user.expect(200, "POST", "/mail/messages/bulk", map[string]any{"type": typ, "ids": ids}, &r)
	if r.Done != len(ids) {
		s.t.Fatalf("%s: %+v", typ, r)
	}
}

func (s *spamTest) learned() store.SpamLearned {
	var v spamView
	s.user.expect(200, "GET", "/mail/spam", nil, &v)
	return v.Learned
}

const flagged = "X-Spam-Flag: YES\r\n"

func TestMarkingSpamMovesItAndTeachesTheFilter(t *testing.T) {
	s := setupSpam(t)
	id := s.add(s.inbox, "win@casino.example", "Win", "cheap pills", "", 0)
	s.mark("spam", id)
	if m := s.get(id); !m.Spam || m.SpamBy != "user" || m.MailboxID != s.junk.ID {
		t.Fatalf("marked: spam %v by %q in %s", m.Spam, m.SpamBy, m.MailboxID)
	}
	if n := s.learned(); n != (store.SpamLearned{Spam: 1}) {
		t.Fatalf("learned %+v", n)
	}
	// One mark is enough to catch the same sender next time, with a reason.
	next := s.add(s.inbox, "win@casino.example", "Hello", "other words", "", 0)
	if got := s.arrive(next); got != "" {
		t.Fatalf("let through: %s", got)
	}
	m := s.get(next)
	if !m.Spam || m.SpamBy != "filter" || m.MailboxID != s.junk.ID || m.SpamScore == nil || *m.SpamScore < 90 || len(m.SpamReasons) == 0 {
		t.Fatalf("caught: %+v", m)
	}
	if n := s.learned(); n.Spam != 1 {
		t.Fatalf("the filter learned from itself: %+v", n)
	}
	// A changed mind takes the lesson back and brings the message home.
	s.tx(func(tx *store.Tx) error { return tx.SetMessageUID(id, 9001) })
	s.mark("not_spam", id)
	if m := s.get(id); m.Spam || m.MailboxID != s.inbox.ID {
		t.Fatalf("not spam: %+v", m)
	}
	if n := s.learned(); n != (store.SpamLearned{Good: 1}) {
		t.Fatalf("after changing it: %+v", n)
	}
	// Moving into the Junk folder says the same as the button.
	s.tx(func(tx *store.Tx) error { return tx.SetMessageUID(id, 9002) })
	s.user.expect(204, "POST", "/mail/messages/"+id+"/move", map[string]any{"mailbox_id": s.junk.ID}, nil)
	if m := s.get(id); !m.Spam || s.learned().Spam != 1 {
		t.Fatalf("moved to junk: %+v", m)
	}
	s.user.expect(204, "DELETE", "/mail/spam/learned", nil, nil)
	if n := s.learned(); n != (store.SpamLearned{}) {
		t.Fatalf("forgotten: %+v", n)
	}
}

func TestFilterLeavesOldMailAndOtherFoldersAlone(t *testing.T) {
	s := setupSpam(t)
	old := s.add(s.inbox, "a@b.example", "Old", "x", flagged, 30*24*time.Hour)
	filed := s.add(s.archive, "a@b.example", "Filed", "x", flagged, 0)
	good := s.add(s.inbox, "anna@friend.example", "Hi", "how are you", "", 0)
	bad := s.add(s.inbox, "a@b.example", "Bad", "x", flagged, 0)
	if got := s.arrive(old, filed, good, bad); got != strings.Join([]string{old, filed, good}, ",") {
		t.Fatalf("let through %s", got)
	}
	if s.get(old).MailboxID != s.inbox.ID || s.get(filed).MailboxID != s.archive.ID || s.get(bad).MailboxID != s.junk.ID {
		t.Fatal("wrong folders")
	}
}

func TestSpamSettings(t *testing.T) {
	s := setupSpam(t)
	c := s.user
	c.expect(400, "PUT", "/mail/spam", map[string]any{"threshold": 10}, nil)
	c.expect(400, "PUT", "/mail/spam", map[string]any{"action": "burn"}, nil)
	var v spamView
	c.expect(200, "PUT", "/mail/spam", map[string]any{"action": "keep", "mark_read": true}, &v)
	if !v.Enabled || v.Threshold != 90 || v.Action != "keep" || v.AIAvailable {
		t.Fatalf("fields left out keep their value: %+v", v)
	}
	// Kept in place: marked, read, and no phone hears of it.
	id := s.add(s.inbox, "a@b.example", "Bad", "x", flagged, 0)
	if s.arrive(id) != "" {
		t.Fatal("let through")
	}
	if m := s.get(id); !m.Spam || !m.Seen || m.MailboxID != s.inbox.ID {
		t.Fatalf("kept: %+v", m)
	}
	id = s.add(s.inbox, "a@b.example", "Bad 2", "x", "", 0)
	s.tx(func(tx *store.Tx) error {
		if err := tx.SetSpam(id, true, "filter"); err != nil {
			return err
		}
		list, err := tx.NewInboxMail(s.me.ID, []string{id})
		if len(list) != 0 {
			t.Error("a phone would hear about spam")
		}
		return err
	})
	c.expect(200, "PUT", "/mail/spam", map[string]any{"action": "delete"}, nil)
	id = s.add(s.inbox, "a@b.example", "Bad 3", "x", flagged, 0)
	s.arrive(id)
	c.expect(404, "GET", "/mail/messages/"+id, nil, nil)
	c.expect(200, "PUT", "/mail/spam", map[string]any{"enabled": false}, nil)
	id = s.add(s.inbox, "a@b.example", "Bad 4", "x", flagged, 0)
	if s.arrive(id) != id {
		t.Fatal("the filter is off")
	}
}

func TestSpamRulesComeFirst(t *testing.T) {
	s := setupSpam(t)
	rule := func(name, value, action string) map[string]any {
		return map[string]any{"name": name, "conditions": []map[string]any{{"field": "from", "op": "contains", "value": value}},
			"actions": []map[string]any{{"type": action}}}
	}
	mixed := rule("Mixed", "x", "spam")
	mixed["actions"] = []map[string]any{{"type": "spam"}, {"type": "star"}}
	s.user.expect(400, "POST", "/mail/rules", mixed, nil)
	s.user.expect(201, "POST", "/mail/rules", rule("Partner", "@partner.example", "not_spam"), nil)
	s.user.expect(201, "POST", "/mail/rules", rule("Pest", "@pest.example", "spam"), nil)
	fine := s.add(s.inbox, "a@partner.example", "Offer", "x", flagged, 0)
	pest := s.add(s.inbox, "a@pest.example", "Hi", "x", "", 0)
	if got := s.arrive(fine, pest); got != fine {
		t.Fatalf("let through %s", got)
	}
	if m := s.get(pest); m.SpamBy != "rule" || !strings.Contains(strings.Join(m.SpamReasons, ""), "Pest") {
		t.Fatalf("by the rule: %+v", m)
	}
	if n := s.learned(); n != (store.SpamLearned{}) {
		t.Fatalf("a rule taught the filter: %+v", n)
	}
}

func TestFilterLearnsFromFoldersAndTrustsPeopleWrittenTo(t *testing.T) {
	s := setupSpam(t)
	sent := store.Mailbox{AccountID: s.work.ID, RemoteName: "Sent", Name: "Sent", Role: "sent", Attributes: []string{}}
	s.tx(func(tx *store.Tx) error { return tx.UpsertMailbox(s.tn.ID, s.me.ID, &sent) })
	var ids []string
	for i := 0; i < 12; i++ {
		ids = append(ids, s.add(s.junk, fmt.Sprintf("s%d@junk%d.example", i, i), "Bonus", "casino bonus pills winner claim jackpot", "", 0),
			s.add(s.archive, fmt.Sprintf("g%d@work%d.example", i, i), "Report", "project meeting agenda budget report invoice", "", 0))
	}
	s.tx(func(tx *store.Tx) error {
		for _, id := range ids {
			if err := tx.SetSeen(id, true); err != nil {
				return err
			}
		}
		return nil
	})
	s.filter.LearnRound(context.Background())
	if n := s.learned(); n != (store.SpamLearned{}) {
		t.Fatalf("mail this fresh may still be corrected: %+v", n)
	}
	s.filter.LearnAfter = 0
	s.filter.LearnRound(context.Background())
	if n := s.learned(); n.Spam != 12 || n.Good != 12 {
		t.Fatalf("learned %+v", n)
	}
	const words = "claim your casino jackpot bonus, pills for every winner"
	stranger := s.add(s.inbox, "new@unknown.example", "Bonus", words, "", 0)
	if s.arrive(stranger) != "" {
		t.Fatalf("spam words from a stranger: %+v", s.get(stranger).SpamScore)
	}
	s.add(sent, "Work@x.test", "To a friend", "x", "", 0)
	s.tx(func(tx *store.Tx) error {
		_, err := tx.StoreMessage(store.NewMessage{TenantID: s.tn.ID, UserID: s.me.ID, AccountID: s.work.ID, MailboxID: sent.ID},
			mailparse.Parse([]byte("From: Work@x.test\r\nTo: Friend@pal.example\r\nSubject: x\r\n\r\nx\r\n")))
		return err
	})
	friend := s.add(s.inbox, "friend@pal.example", "Report", "budget meeting agenda", "", 0)
	if s.arrive(friend) != friend || *s.get(friend).SpamScore != 0 {
		t.Fatalf("a friend: %+v", s.get(friend).SpamScore)
	}

	// Another user's filter knows nothing of this.
	s.tx(func(tx *store.Tx) error {
		counts, err := tx.SpamTokens(store.NewID(), s.tn.ID, []string{"word:casino"})
		if len(counts) != 0 {
			t.Error("one user's words reached another")
		}
		return err
	})
	err := s.st.Tx(context.Background(), store.UserScope(s.tn.ID, store.NewID()), func(tx *store.Tx) error {
		counts, err := tx.SpamTokens(s.me.ID, s.tn.ID, []string{"word:casino"})
		if len(counts) != 0 {
			t.Error("the database let a user read another's words")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPOP3SpamGoesToAFolderOfItsOwn(t *testing.T) {
	s := setupSpam(t)
	pop := store.MailAccount{ID: store.NewID(), TenantID: s.tn.ID, UserID: s.me.ID, Name: "Pop", Email: "pop@x.test",
		InProtocol: "pop3", InHost: "h", InPort: 995, InSecurity: "tls", InUsername: "u", InPassword: "x",
		SMTPHost: "h", SMTPPort: 465, SMTPSecurity: "tls", SyncIntervalMinutes: 5}
	inbox := store.Mailbox{AccountID: pop.ID, RemoteName: "INBOX", Name: "Inbox", Role: "inbox", Attributes: []string{}}
	s.tx(func(tx *store.Tx) error {
		if err := tx.CreateMailAccount(&pop); err != nil {
			return err
		}
		return tx.UpsertMailbox(s.tn.ID, s.me.ID, &inbox)
	})
	id := s.add(inbox, "a@b.example", "Bad", "x", flagged, 0)
	if s.arrive(id) != "" || s.get(id).MailboxID == inbox.ID {
		t.Fatal("not moved")
	}
	s.tx(func(tx *store.Tx) error {
		known, err := tx.KnownUIDLs(pop.ID)
		if len(known) != 1 {
			t.Errorf("the next sync would download it again: %v", known)
		}
		return err
	})
	s.mark("not_spam", id)
	if s.get(id).MailboxID != inbox.ID {
		t.Fatal("not back in the inbox")
	}
}

func TestAIOpinionOnUnsureMail(t *testing.T) {
	s := setupSpam(t)
	var answer atomic.Value // read by the fake server
	answer.Store("SPAM")
	ai := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q}}]}`, answer.Load())
	}))
	defer ai.Close()
	s.tx(func(tx *store.Tx) error {
		set := lastServer.settings
		if _, err := set.Apply(tx, settings.Platform, "", map[string]json.RawMessage{
			"ai.localai_url": json.RawMessage(`"` + ai.URL + `"`), "ai.chat_model": json.RawMessage(`"m"`)}, ""); err != nil {
			return err
		}
		_, err := set.Apply(tx, settings.Tenant, s.tn.ID, map[string]json.RawMessage{"ai.enabled": json.RawMessage(`true`)}, "")
		return err
	})
	var v spamView
	s.user.expect(200, "PUT", "/mail/spam", map[string]any{"use_ai": true}, &v)
	if !v.AIAvailable {
		t.Fatal("AI is available")
	}
	ask := func(id string) (first, second string) {
		out := make(chan []string, 2)
		s.filter.Process(context.Background(), actions.Actor{TenantID: s.tn.ID, UserID: s.me.ID}, []string{id},
			func(_ context.Context, ids []string) { out <- ids })
		first = strings.Join(<-out, ",")
		select {
		case ids := <-out:
			return first, strings.Join(ids, ",")
		case <-time.After(5 * time.Second):
			t.Fatal("the message was never handed on")
		}
		return
	}
	id := s.add(s.inbox, "a@new.example", "An offer", "x", "", 0)
	if a, b := ask(id); a != "" || b != "" || !s.get(id).Spam {
		t.Fatalf("AI says spam: %q %q", a, b)
	}
	answer.Store("GOOD")
	id = s.add(s.inbox, "b@new.example", "An offer", "x", "", 0)
	if a, b := ask(id); a != "" || b != id || s.get(id).Spam {
		t.Fatalf("AI says good: %q %q", a, b)
	}
	ai.Close() // a dead AI server holds nothing back
	id = s.add(s.inbox, "c@new.example", "An offer", "x", "", 0)
	if _, b := ask(id); b != id {
		t.Fatalf("without AI: %q", b)
	}
}
