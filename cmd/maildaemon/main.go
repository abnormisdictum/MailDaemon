// Command maildaemon is the MailDaemon server.
//
//	maildaemon [serve]     run the server (default)
//	maildaemon healthcheck exit 0 if the local server answers /healthz
//	maildaemon version     print the version
package main

import (
	"context"
	"fmt"
	"github.com/abnormisdictum/maildaemon/internal/events"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // time zones for users, even in a minimal container

	"github.com/abnormisdictum/maildaemon/internal/actions"
	"github.com/abnormisdictum/maildaemon/internal/activity"
	"github.com/abnormisdictum/maildaemon/internal/api"
	"github.com/abnormisdictum/maildaemon/internal/config"
	"github.com/abnormisdictum/maildaemon/internal/embedder"
	"github.com/abnormisdictum/maildaemon/internal/mailsync"
	"github.com/abnormisdictum/maildaemon/internal/rules"
	"github.com/abnormisdictum/maildaemon/internal/seal"
	"github.com/abnormisdictum/maildaemon/internal/settings"
	"github.com/abnormisdictum/maildaemon/internal/spamfilter"
	"github.com/abnormisdictum/maildaemon/internal/store"
	"github.com/abnormisdictum/maildaemon/internal/tagger"
	"github.com/abnormisdictum/maildaemon/internal/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "serve":
		os.Exit(serve())
	case "healthcheck":
		os.Exit(healthcheck())
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprintln(os.Stderr, "usage: maildaemon [serve|healthcheck|version]")
		os.Exit(2)
	}
}

func serve() int {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	cfg, err := config.Load()
	if err != nil {
		log.Error("invalid configuration", "err", err)
		return 1
	}
	if !cfg.DB.Configured() {
		log.Error("database password is not set (MAILDAEMON_DB_PASSWORD or /run/secrets/maildaemon_db_password)")
		return 1
	}
	if cfg.DB.Clustered() && cfg.DB.UnverifiedTLS() {
		log.Warn("several database servers are configured but the connection to them is not verified; set MAILDAEMON_DB_SSLMODE to verify-full (or at least require)",
			"sslmode", cfg.DB.SSLMode)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		log.Error("data directory is not writable", "dir", cfg.DataDir, "err", err)
		return 1
	}
	sealer, err := seal.LoadOrCreate(cfg.DataDir)
	if err != nil {
		log.Error("master key unavailable", "err", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	st, err := connect(ctx, log, cfg.DB.DSN())
	if err != nil {
		log.Error("database unavailable", "err", err)
		return 1
	}
	defer st.Close()
	if err := st.Migrate(ctx); err != nil {
		log.Error("database migration failed", "err", err)
		return 1
	}

	vectors, err := st.EnsureVectorSchema(ctx)
	if err != nil {
		log.Error("cannot prepare semantic search", "err", err)
		return 1
	}
	if !vectors {
		log.Warn("the database has no pgvector extension; semantic search is off (use the pgvector/pgvector image)")
	}

	set := &settings.Service{Sealer: sealer}
	board := activity.New()
	emb := embedder.New(log, st, set, vectors)
	emb.Activity = board
	go emb.Run(ctx)
	tag := tagger.New(log, st, set)
	tag.Activity = board
	go tag.Run(ctx)
	worker := mailsync.New(log, st, set)
	worker.Activity = board
	engine := &rules.Engine{Store: st, Log: log, Kick: worker.Kick}
	apiServer := api.New(log, st, set, worker, emb, tag, version, web.Handler())
	apiServer.SetActivity(board)
	notifier := apiServer.Notifier()
	notifier.Activity = board
	filter := spamfilter.New(log, st, set, worker.Kick)
	filter.Activity = board
	go filter.Run(ctx)
	worker.OnStored = func(ctx context.Context, a store.MailAccount, ids []string) {
		who := actions.Actor{TenantID: a.TenantID, UserID: a.UserID}
		// Spam first, then rules, so phones hear only about good mail still in the inbox.
		filter.Process(ctx, who, ids, func(ctx context.Context, ids []string) {
			engine.Process(ctx, who, ids)
			notifier.NewMail(a.TenantID, a.UserID, ids)
			apiServer.AnnounceNewMail(ctx, a.UserID, ids)
		})
	}
	worker.OnChanged = func(a store.MailAccount) {
		apiServer.Events().Publish(a.UserID, events.Event{Type: "changed"})
	}
	worker.OnNewMail = func() { emb.Kick(); tag.Kick() }
	go worker.Run(ctx)
	token, err := apiServer.PrepareSetup(ctx)
	if err != nil {
		log.Error("setup check failed", "err", err)
		return 1
	}
	if token != "" {
		log.Warn("SETUP REQUIRED: open the web interface and enter this setup token", "setup_token", token)
	}

	go cleanupSessions(ctx, log, st)

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           apiServer.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("maildaemon started", "version", version, "listen", cfg.Listen)

	select {
	case err := <-errc:
		log.Error("server stopped", "err", err)
		return 1
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error("shutdown incomplete", "err", err)
		return 1
	}
	return 0
}

// connect retries for up to a minute, so the app tolerates a database that
// is still starting.
func connect(ctx context.Context, log *slog.Logger, dsn string) (*store.Store, error) {
	deadline := time.Now().Add(time.Minute)
	for {
		attemptCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		st, err := store.Open(attemptCtx, dsn)
		cancel()
		if err == nil {
			return st, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil, err
		}
		log.Warn("waiting for database", "err", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func cleanupSessions(ctx context.Context, log *slog.Logger, st *store.Store) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := st.Tx(ctx, store.SystemScope(), func(tx *store.Tx) error {
				return tx.DeleteExpiredSessions()
			}); err != nil {
				log.Warn("session cleanup failed", "err", err)
			}
		}
	}
}

// healthcheck is used by the container HEALTHCHECK; the image has no shell or curl.
func healthcheck() int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	host, port, _ := net.SplitHostPort(cfg.Listen) // validated by config.Load
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(os.Stderr, "unhealthy:", resp.Status)
		return 1
	}
	return 0
}
