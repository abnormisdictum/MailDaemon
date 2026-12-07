// Command maildaemon is the MailDaemon server.
//
//	maildaemon [serve]     run the server (default)
//	maildaemon healthcheck exit 0 if the local server answers /healthz
//	maildaemon version     print the version
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/abnormisdictum/maildaemon/internal/config"
	"github.com/abnormisdictum/maildaemon/internal/server"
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
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		log.Error("data directory is not writable", "dir", cfg.DataDir, "err", err)
		return 1
	}

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           server.New(log, dbReachable(cfg.DB)),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("maildaemon started", "version", version, "listen", cfg.Listen, "db_configured", cfg.DB.Configured())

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

// dbReachable checks that the database accepts TCP connections. It will be
// replaced by a real ping once the database layer lands.
func dbReachable(db config.DB) server.Checker {
	return func(ctx context.Context) error {
		if !db.Configured() {
			return errors.New("database password not configured")
		}
		var d net.Dialer
		conn, err := d.DialContext(ctx, "tcp", db.Addr())
		if err != nil {
			return err
		}
		return conn.Close()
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
