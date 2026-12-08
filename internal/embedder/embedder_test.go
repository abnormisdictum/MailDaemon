package embedder

// Integration test of semantic search. It needs PostgreSQL with pgvector:
//   TEST_DATABASE_URL         a superuser URL; a database is created for the
//                             test and pgvector enabled in it (skipped if the
//                             extension is not installed), or
//   TEST_VECTOR_DATABASE_URL  an existing database with pgvector, used as is.

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"hash/fnv"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/abnormisdictum/maildaemon/internal/mailparse"
	"github.com/abnormisdictum/maildaemon/internal/seal"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

func vectorStore(t *testing.T) *store.Store {
	t.Helper()
	dsn := os.Getenv("TEST_VECTOR_DATABASE_URL")
	if dsn == "" {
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
		name := "md_vec_" + hex.EncodeToString(b)
		if _, err := adb.Exec(`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'md_test_app') THEN
			CREATE ROLE md_test_app LOGIN NOSUPERUSER PASSWORD 'md_test_app'; END IF; END $$`); err != nil {
			t.Fatal(err)
		}
		if _, err := adb.Exec(`CREATE DATABASE ` + name + ` OWNER md_test_app`); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { adb.Exec(`DROP DATABASE ` + name + ` WITH (FORCE)`) })
		u, _ := url.Parse(admin)
		u.Path = "/" + name
		sdb, err := sql.Open("postgres", u.String())
		if err != nil {
			t.Fatal(err)
		}
		_, err = sdb.Exec(`CREATE EXTENSION IF NOT EXISTS vector`)
		sdb.Close()
		if err != nil {
			t.Skipf("pgvector is not installed in this PostgreSQL: %v", err)
		}
		u.User = url.UserPassword("md_test_app", "md_test_app")
		dsn = u.String()
	}
	st, err := store.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	ok, err := st.EnsureVectorSchema(context.Background())
	if err != nil || !ok {
		t.Fatalf("vector schema: %v %v", ok, err)
	}
	return st
}

// bagOfWords is a deterministic stand-in for an embedding model: similar
// words give similar vectors.
func bagOfWords(text string, dims int) []float32 {
	v := make([]float32, dims)
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.Trim(w, ".,:<>?!")
		for _, syn := range []string{w, map[string]string{"bill": "invoice", "payment": "invoice", "pay": "invoice"}[w]} {
			if syn == "" {
				continue
			}
			h := fnv.New32a()
			h.Write([]byte(syn))
			v[h.Sum32()%uint32(dims)]++
		}
	}
	var n float64
	for _, x := range v {
		n += float64(x * x)
	}
	if n > 0 {
		for i := range v {
			v[i] /= float32(math.Sqrt(n))
		}
	}
	return v
}

func TestSemanticSearch(t *testing.T) {
	st := vectorStore(t)
	ctx := context.Background()

	calls := 0
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input      []string `json:"input"`
			Dimensions int      `json:"dimensions"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		calls++
		var data []map[string]any
		for i, in := range req.Input {
			data = append(data, map[string]any{"index": i, "embedding": bagOfWords(in, req.Dimensions)})
		}
		json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer llm.Close()

	sealer, _ := seal.New(make([]byte, 32))
	set := &settings.Service{Sealer: sealer}
	e := New(slog.New(slog.NewTextHandler(io.Discard, nil)), st, set, true)

	var user, other store.User
	err := st.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		if _, err := set.Apply(tx, settings.Platform, "", map[string]json.RawMessage{
			"ai.localai_url": json.RawMessage(`"` + llm.URL + `"`), "ai.embedding_model": json.RawMessage(`"minilm"`),
			"ai.embedding_dimensions": json.RawMessage(`384`)}, ""); err != nil {
			return err
		}
		for i, name := range []string{"On", "Off"} {
			tn, err := tx.CreateTenant(name)
			if err != nil {
				return err
			}
			if i == 0 {
				if _, err := set.Apply(tx, settings.Tenant, tn.ID, map[string]json.RawMessage{"ai.enabled": json.RawMessage(`true`)}, ""); err != nil {
					return err
				}
			}
			u := store.User{TenantID: tn.ID, Email: name + "@t.test", Name: name, Role: store.RoleUser, PasswordHash: "x"}
			if err := tx.CreateUser(&u); err != nil {
				return err
			}
			if i == 0 {
				user = u
			} else {
				other = u
			}
			acct := store.MailAccount{ID: store.NewID(), TenantID: tn.ID, UserID: u.ID, Name: "M", Email: u.Email,
				InProtocol: "imap", InHost: "h", InPort: 993, InSecurity: "tls", InUsername: "u", InPassword: "x",
				SMTPHost: "h", SMTPPort: 465, SMTPSecurity: "tls", SyncIntervalMinutes: 5}
			if err := tx.CreateMailAccount(&acct); err != nil {
				return err
			}
			mb := store.Mailbox{AccountID: acct.ID, RemoteName: "INBOX", Name: "INBOX", Attributes: []string{}}
			if err := tx.UpsertMailbox(tn.ID, u.ID, &mb); err != nil {
				return err
			}
			for _, raw := range []string{
				"Subject: Invoice 1234\r\n\r\nThe invoice for December is due on Friday.\r\n",
				"Subject: Football\r\n\r\nTraining moves to Thursday evening.\r\n",
				"Subject: Garden\r\n\r\nThe roses need water and the hedge needs cutting.\r\n",
			} {
				if _, err := tx.StoreMessage(store.NewMessage{TenantID: tn.ID, UserID: u.ID, AccountID: acct.ID, MailboxID: mb.ID},
					mailparse.Parse([]byte(raw))); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	index := func() {
		t.Helper()
		for i := 0; i < 10 && e.round(ctx) == 0; i++ {
		}
		if msg := e.LastError(); msg != "" {
			t.Fatalf("indexing error: %s", msg)
		}
	}
	stats := func(model string, dims int) (int, int) {
		var done, total int
		st.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) { done, total, err = tx.EmbeddingStats(model, dims); return err })
		return done, total
	}

	index()
	if done, total := stats("minilm", 384); done != 3 || total != 3 {
		t.Fatalf("indexed %d of %d; only the organization that allows AI must be indexed", done, total)
	}

	// "pay the bill" shares no word with "invoice" but means the same here.
	search := func(userID string, dims int) []store.AIDoc {
		t.Helper()
		var docs []store.AIDoc
		err := st.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
			docs, err = tx.SemanticSearch(userID, "minilm", bagOfWords("when must I pay the bill", dims), 3, 500)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return docs
	}
	if docs := search(user.ID, 384); len(docs) == 0 || docs[0].Subject != "Invoice 1234" {
		t.Fatalf("semantic search ranked %+v", docs)
	}
	if docs := search(other.ID, 384); len(docs) != 0 {
		t.Fatal("mail of an organization without AI must not be indexed")
	}

	// Changing the dimension count re-indexes everything with its own index.
	if err := st.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		_, err := set.Apply(tx, settings.Platform, "", map[string]json.RawMessage{"ai.embedding_dimensions": json.RawMessage(`128`)}, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	before := calls
	index()
	if done, _ := stats("minilm", 128); done != 3 || calls == before {
		t.Fatalf("re-index after a dimension change: %d done", done)
	}
	if docs := search(user.ID, 128); len(docs) == 0 || docs[0].Subject != "Invoice 1234" {
		t.Fatalf("semantic search after re-index ranked %+v", docs)
	}

	// Turning AI off for the organization removes its embeddings.
	if err := st.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		_, err := set.Apply(tx, settings.Tenant, user.TenantID, map[string]json.RawMessage{"ai.enabled": json.RawMessage(`false`)}, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	index()
	if done, total := stats("minilm", 128); done != 0 || total != 0 {
		t.Fatalf("embeddings left after AI was turned off: %d", done)
	}
}
