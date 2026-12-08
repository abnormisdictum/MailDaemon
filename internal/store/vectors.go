package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// Semantic search uses pgvector. The embeddings table is created by the app
// at startup when the extension exists (it is installed by the database's
// first-start script, which needs superuser rights), so a database without
// pgvector still works, just without semantic search.
//
// The embedding column has no fixed dimension, so the administrator can
// change the embedding model and its dimension count. Each dimension count
// gets its own partial HNSW index on embedding::vector(n).

// MaxVectorDims is the largest dimension count an HNSW index supports.
const MaxVectorDims = 2000

// VectorsAvailable reports whether the pgvector extension is installed.
func (s *Store) VectorsAvailable(ctx context.Context) (bool, error) {
	var ok bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'vector')`).Scan(&ok)
	return ok, err
}

// EnsureVectorSchema creates the embeddings table if pgvector is installed.
// It reports whether semantic search is available.
func (s *Store) EnsureVectorSchema(ctx context.Context) (bool, error) {
	ok, err := s.VectorsAvailable(ctx)
	if err != nil || !ok {
		return false, err
	}
	_, err = s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS message_embeddings (
		  message_id uuid PRIMARY KEY REFERENCES messages (id) ON DELETE CASCADE,
		  tenant_id  uuid NOT NULL,
		  user_id    uuid NOT NULL,
		  model      text NOT NULL,
		  dims       int NOT NULL,
		  embedding  vector NOT NULL,
		  created_at timestamptz NOT NULL DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS message_embeddings_user_idx ON message_embeddings (user_id, model, dims);
		ALTER TABLE message_embeddings ADD COLUMN IF NOT EXISTS max_chars int NOT NULL DEFAULT 0;
		-- Messages the embedding model rejected even with shortened text. They
		-- are skipped until the model, dimensions or text length change.
		CREATE TABLE IF NOT EXISTS message_embedding_failures (
		  message_id uuid PRIMARY KEY REFERENCES messages (id) ON DELETE CASCADE,
		  tenant_id  uuid NOT NULL,
		  user_id    uuid NOT NULL,
		  model      text NOT NULL,
		  dims       int NOT NULL,
		  max_chars  int NOT NULL,
		  error      text NOT NULL,
		  failed_at  timestamptz NOT NULL DEFAULT now()
		);
		ALTER TABLE message_embedding_failures ENABLE ROW LEVEL SECURITY;
		ALTER TABLE message_embedding_failures FORCE ROW LEVEL SECURITY;
		ALTER TABLE message_embeddings ENABLE ROW LEVEL SECURITY;
		ALTER TABLE message_embeddings FORCE ROW LEVEL SECURITY;
		DO $$ BEGIN
		  IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE tablename = 'message_embeddings' AND policyname = 'owner') THEN
		    CREATE POLICY owner ON message_embeddings
		      USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
		  END IF;
		  IF NOT EXISTS (SELECT 1 FROM pg_policies WHERE tablename = 'message_embedding_failures' AND policyname = 'owner') THEN
		    CREATE POLICY owner ON message_embedding_failures
		      USING (app_owner_allows(tenant_id, user_id)) WITH CHECK (app_owner_allows(tenant_id, user_id));
		  END IF;
		END $$;`)
	return err == nil, err
}

// EnsureVectorIndex creates the HNSW index for one dimension count.
func (s *Store) EnsureVectorIndex(ctx context.Context, dims int) error {
	if dims < 1 || dims > MaxVectorDims {
		return fmt.Errorf("embedding dimensions must be between 1 and %d", MaxVectorDims)
	}
	n := strconv.Itoa(dims) // validated integer, safe to place in SQL
	_, err := s.db.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS message_embeddings_hnsw_`+n+
		` ON message_embeddings USING hnsw ((embedding::vector(`+n+`)) vector_cosine_ops) WHERE dims = `+n)
	return err
}

// EmbedJob is a message waiting for its embedding.
type EmbedJob struct {
	MessageID, TenantID, UserID string
	Text                        string
}

// MessagesToEmbed returns messages, newest first, without an embedding for
// the current model, dimensions and text length, skipping those recorded as
// failed for the same. Only organizations that allow AI are included, so no
// one else's mail is sent to the AI server. Text is cut to maxText characters.
func (t *Tx) MessagesToEmbed(model string, dims, limit, maxText int) ([]EmbedJob, error) {
	rows, err := t.query(`SELECT m.id, m.tenant_id, m.user_id,
		left('Subject: ' || m.subject || E'\nFrom: ' || trim(m.from_name || ' <' || m.from_address || '>') || E'\n\n' || left(m.text_body, $4), $4)
		FROM messages m
		JOIN settings s ON s.tenant_id = m.tenant_id AND s.key = 'ai.enabled' AND s.value = 'true'::jsonb
		LEFT JOIN message_embeddings e ON e.message_id = m.id
		WHERE (e.message_id IS NULL OR e.model <> $1 OR e.dims <> $2 OR e.max_chars <> $4)
		AND NOT EXISTS (SELECT 1 FROM message_embedding_failures f WHERE f.message_id = m.id
			AND f.model = $1 AND f.dims = $2 AND f.max_chars = $4)
		ORDER BY m.sort_date DESC LIMIT $3`, model, dims, limit, maxText)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EmbedJob
	for rows.Next() {
		var j EmbedJob
		if err := rows.Scan(&j.MessageID, &j.TenantID, &j.UserID, &j.Text); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// vectorLiteral formats v for pgvector, e.g. "[0.1,0.2]".
func vectorLiteral(v []float32) string {
	var sb strings.Builder
	sb.Grow(len(v) * 10)
	sb.WriteByte('[')
	for i, f := range v {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(strconv.FormatFloat(float64(f), 'g', 7, 32))
	}
	sb.WriteByte(']')
	return sb.String()
}

// SaveEmbedding stores or replaces a message's embedding. maxChars is the
// text-length setting it was made with.
func (t *Tx) SaveEmbedding(j EmbedJob, model string, maxChars int, v []float32) error {
	if _, err := t.exec(`DELETE FROM message_embedding_failures WHERE message_id = $1`, j.MessageID); err != nil {
		return err
	}
	_, err := t.exec(`INSERT INTO message_embeddings (message_id, tenant_id, user_id, model, dims, max_chars, embedding)
		VALUES ($1, $2, $3, $4, $5, $6, $7::vector)
		ON CONFLICT (message_id) DO UPDATE SET model = EXCLUDED.model, dims = EXCLUDED.dims,
			max_chars = EXCLUDED.max_chars, embedding = EXCLUDED.embedding, created_at = now()`,
		j.MessageID, j.TenantID, j.UserID, model, len(v), maxChars, vectorLiteral(v))
	return err
}

// SaveEmbeddingFailure records that a message could not be embedded, so it
// is skipped until the model, dimensions or text length change.
func (t *Tx) SaveEmbeddingFailure(j EmbedJob, model string, dims, maxChars int, msg string) error {
	_, err := t.exec(`INSERT INTO message_embedding_failures (message_id, tenant_id, user_id, model, dims, max_chars, error)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (message_id) DO UPDATE SET model = EXCLUDED.model, dims = EXCLUDED.dims,
			max_chars = EXCLUDED.max_chars, error = EXCLUDED.error, failed_at = now()`,
		j.MessageID, j.TenantID, j.UserID, model, dims, maxChars, msg)
	return err
}

// DeleteDisabledEmbeddings removes the embeddings of organizations that no
// longer allow AI.
func (t *Tx) DeleteDisabledEmbeddings() error {
	if _, err := t.exec(`DELETE FROM message_embedding_failures e WHERE NOT EXISTS (SELECT 1 FROM settings s
		WHERE s.tenant_id = e.tenant_id AND s.key = 'ai.enabled' AND s.value = 'true'::jsonb)`); err != nil {
		return err
	}
	_, err := t.exec(`DELETE FROM message_embeddings e WHERE NOT EXISTS (SELECT 1 FROM settings s
		WHERE s.tenant_id = e.tenant_id AND s.key = 'ai.enabled' AND s.value = 'true'::jsonb)`)
	return err
}

// EmbeddingStats counts messages of AI-enabled organizations, how many have
// an embedding for the current settings, and how many could not be embedded.
func (t *Tx) EmbeddingStats(model string, dims, maxChars int) (done, failed, total int, err error) {
	err = t.queryRow(`SELECT
		(SELECT count(*) FROM message_embeddings e JOIN settings s ON s.tenant_id = e.tenant_id
			AND s.key = 'ai.enabled' AND s.value = 'true'::jsonb WHERE e.model = $1 AND e.dims = $2 AND e.max_chars = $3),
		(SELECT count(*) FROM message_embedding_failures f JOIN settings s ON s.tenant_id = f.tenant_id
			AND s.key = 'ai.enabled' AND s.value = 'true'::jsonb WHERE f.model = $1 AND f.dims = $2 AND f.max_chars = $3),
		(SELECT count(*) FROM messages m JOIN settings s ON s.tenant_id = m.tenant_id
			AND s.key = 'ai.enabled' AND s.value = 'true'::jsonb)`, model, dims, maxChars).Scan(&done, &failed, &total)
	return done, failed, total, err
}

// RecentEmbeddingFailure returns the latest failure message, if any.
func (t *Tx) RecentEmbeddingFailure(model string, dims, maxChars int) (string, error) {
	var msg string
	err := t.queryRow(`SELECT coalesce((SELECT error FROM message_embedding_failures
		WHERE model = $1 AND dims = $2 AND max_chars = $3 ORDER BY failed_at DESC LIMIT 1), '')`, model, dims, maxChars).Scan(&msg)
	return msg, err
}

// SemanticSearch returns a user's messages closest in meaning to v.
func (t *Tx) SemanticSearch(userID, model string, v []float32, limit, maxText int, scope *MailScope) ([]AIDoc, error) {
	dims := len(v)
	if dims < 1 || dims > MaxVectorDims {
		return nil, fmt.Errorf("invalid embedding size %d", dims)
	}
	// Keep scanning the index until enough of this user's rows are found (pgvector 0.8+).
	if _, err := t.exec(`SELECT set_config('hnsw.iterative_scan', 'relaxed_order', true)`); err != nil {
		return nil, err
	}
	n := strconv.Itoa(dims) // matches the partial index for this dimension count
	args := []any{userID, model, vectorLiteral(v), maxText, limit}
	where := ""
	if c := scope.clause("m.", func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }); c != "" {
		where = " AND " + c
	}
	rows, err := t.query(`SELECT m.id, m.subject, m.from_name, m.from_address, m.sort_date, left(m.text_body, $4)
		FROM message_embeddings e JOIN messages m ON m.id = e.message_id
		WHERE e.dims = `+n+` AND e.user_id = $1 AND e.model = $2`+where+`
		ORDER BY e.embedding::vector(`+n+`) <=> $3::vector(`+n+`)
		LIMIT $5`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AIDoc
	for rows.Next() {
		var d AIDoc
		if err := rows.Scan(&d.ID, &d.Subject, &d.FromName, &d.FromAddress, &d.Date, &d.Text); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
