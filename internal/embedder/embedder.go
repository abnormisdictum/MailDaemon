// Package embedder computes semantic-search embeddings for stored mail in
// the background, using the platform's AI server.
package embedder

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/ai"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/store"
)

const (
	batchSize = 32
	textChars = 2000 // per message; small embedding models read about 256-512 tokens
)

// Config is the embedding setup from the platform settings.
type Config struct {
	Client ai.Client
	Model  string
	Dims   int
}

// Embedder keeps the embeddings index up to date.
type Embedder struct {
	log      *slog.Logger
	store    *store.Store
	settings *settings.Service
	vectors  bool // pgvector is installed

	mu      sync.Mutex
	lastErr string
	indexed map[int]bool // dimension counts with an index
	kick    chan struct{}
}

// New creates an embedder. vectors reports whether pgvector is installed.
func New(log *slog.Logger, st *store.Store, set *settings.Service, vectors bool) *Embedder {
	return &Embedder{log: log, store: st, settings: set, vectors: vectors, indexed: map[int]bool{}, kick: make(chan struct{}, 1)}
}

// Available reports whether the database supports semantic search.
func (e *Embedder) Available() bool { return e != nil && e.vectors }

// LastError is the most recent indexing error ("" when fine).
func (e *Embedder) LastError() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lastErr
}

func (e *Embedder) setErr(s string) {
	e.mu.Lock()
	e.lastErr = s
	e.mu.Unlock()
}

// Kick asks for an immediate indexing round.
func (e *Embedder) Kick() {
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

// Config reads the embedding settings.
func (e *Embedder) Config(ctx context.Context) (Config, error) {
	var c Config
	err := e.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		if c.Client.BaseURL, err = e.settings.Str(tx, settings.Platform, "", "ai.localai_url"); err != nil {
			return err
		}
		if c.Client.APIKey, err = e.settings.Secret(tx, settings.Platform, "", "ai.localai_api_key"); err != nil {
			return err
		}
		if c.Model, err = e.settings.Str(tx, settings.Platform, "", "ai.embedding_model"); err != nil {
			return err
		}
		c.Dims, err = e.settings.Int(tx, settings.Platform, "", "ai.embedding_dimensions")
		return err
	})
	return c, err
}

// Ready reports whether semantic search can be used with c.
func (e *Embedder) Ready(c Config) bool {
	return e.Available() && c.Client.BaseURL != "" && c.Model != "" && c.Dims > 0
}

// Run indexes until ctx ends.
func (e *Embedder) Run(ctx context.Context) {
	if !e.vectors {
		return
	}
	for {
		wait := e.round(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		case <-e.kick:
		}
	}
}

// round embeds one batch and returns how long to wait before the next.
func (e *Embedder) round(ctx context.Context) time.Duration {
	c, err := e.Config(ctx)
	if err != nil {
		e.setErr(err.Error())
		return time.Minute
	}
	if err := e.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error { return tx.DeleteDisabledEmbeddings() }); err != nil {
		e.log.Warn("cannot remove embeddings of organizations without AI", "err", err)
	}
	if !e.Ready(c) {
		e.setErr("")
		return time.Minute
	}
	if !e.indexed[c.Dims] {
		if err := e.store.EnsureVectorIndex(ctx, c.Dims); err != nil {
			e.setErr("cannot create the search index: " + err.Error())
			return 5 * time.Minute
		}
		e.indexed[c.Dims] = true
	}
	var jobs []store.EmbedJob
	if err := e.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) (err error) {
		jobs, err = tx.MessagesToEmbed(c.Model, c.Dims, batchSize, textChars)
		return err
	}); err != nil {
		e.setErr(err.Error())
		return time.Minute
	}
	if len(jobs) == 0 {
		e.setErr("")
		return 30 * time.Second
	}
	texts := make([]string, len(jobs))
	for i, j := range jobs {
		texts[i] = j.Text
	}
	ectx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	vecs, err := c.Client.Embed(ectx, c.Model, c.Dims, texts)
	if err != nil {
		var dimErr *ai.DimensionError
		if errors.As(err, &dimErr) {
			e.setErr(err.Error())
			return 5 * time.Minute
		}
		e.setErr(err.Error())
		e.log.Warn("embedding failed", "err", err)
		return time.Minute
	}
	if err := e.store.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
		for i, j := range jobs {
			if err := tx.SaveEmbedding(j, c.Model, vecs[i]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		e.setErr(err.Error())
		return time.Minute
	}
	e.setErr("")
	return 0 // more may be waiting
}
