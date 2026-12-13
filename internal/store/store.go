// Package store is MailDaemon's PostgreSQL data layer.
//
// All queries run inside Store.Tx, which sets the row-level-security scope for
// the transaction. Tenant-scoped transactions cannot see other tenants' rows.
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/lib/pq"
)

//go:embed migrations/*.sql
var migrations embed.FS

// ErrNotFound is returned when a row does not exist in the current scope.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned when a unique constraint is violated.
var ErrConflict = errors.New("already exists")

// ErrUnavailable is returned when no database server accepts writes, for
// example for the few seconds while a standby takes over from a failed primary.
var ErrUnavailable = errors.New("database unavailable")

// Scope decides which rows a transaction may see.
type Scope struct {
	system   bool
	tenantID string
	userID   string
}

// SystemScope is platform-wide access. Use it only for platform-admin work,
// login and session lookup.
func SystemScope() Scope { return Scope{system: true} }

// TenantScope limits access to one tenant's rows. It does not include any
// user's mail.
func TenantScope(id string) Scope { return Scope{tenantID: id} }

// UserScope limits access to one user's mail.
func UserScope(tenantID, userID string) Scope { return Scope{tenantID: tenantID, userID: userID} }

// Store wraps the database handle.
type Store struct{ db *sql.DB }

// Open connects and verifies the connection.
func Open(ctx context.Context, dsn string) (*Store, error) {
	st, err := newStore(dsn)
	if err != nil {
		return nil, err
	}
	if err := st.db.PingContext(ctx); err != nil {
		st.db.Close()
		return nil, err
	}
	return st, nil
}

// newStore prepares the pool without connecting.
func newStore(dsn string) (*Store, error) {
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(maxOpenConns)
	db.SetMaxIdleConns(maxIdleConns)
	db.SetConnMaxIdleTime(5 * time.Minute)
	db.SetConnMaxLifetime(30 * time.Minute) // so a connection never outlives a change of primary for long
	return &Store{db: db}, nil
}

// Close closes the pool.
func (s *Store) Close() error { return s.db.Close() }

// Ping checks the connection.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

const (
	maxOpenConns = 20
	maxIdleConns = 5
	// beginAttempts is how often a transaction is started before giving up;
	// the pauses between attempts grow by beginPause each time.
	beginAttempts = 4
	beginPause    = 400 * time.Millisecond
)

// Tx runs fn in a transaction with the given scope. The transaction commits if
// fn returns nil and rolls back otherwise.
func (s *Store) Tx(ctx context.Context, scope Scope, fn func(*Tx) error) error {
	settings, err := scope.settings()
	if err != nil {
		return err
	}
	tx, err := s.begin(ctx, settings)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after commit

	if err := fn(&Tx{tx: tx, ctx: ctx}); err != nil {
		return err
	}
	return tx.Commit()
}

// settings is what the transaction tells the database about its scope.
func (sc Scope) settings() ([3]string, error) {
	switch {
	case sc.system:
		return [3]string{"system", sc.tenantID, sc.userID}, nil
	case sc.tenantID == "":
		return [3]string{}, errors.New("store: scope without tenant id")
	case sc.userID != "":
		return [3]string{"user", sc.tenantID, sc.userID}, nil
	}
	return [3]string{"tenant", sc.tenantID, sc.userID}, nil
}

// begin starts a transaction with the scope set. Nothing has run yet when
// that fails, so it is safe to try again, which lets a request ride out the
// moment a standby takes over.
func (s *Store) begin(ctx context.Context, scope [3]string) (*sql.Tx, error) {
	var err error
	for attempt := 0; attempt < beginAttempts; attempt++ {
		if attempt > 0 {
			s.dropIdle()
			if err := pause(ctx, time.Duration(attempt)*beginPause); err != nil {
				return nil, err
			}
		}
		var tx *sql.Tx
		if tx, err = s.beginOnce(ctx, scope); err == nil {
			return tx, nil
		}
		if !retryable(err) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
}

func (s *Store) beginOnce(ctx context.Context, scope [3]string) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, connectError{err}
	}
	if _, err := tx.ExecContext(ctx,
		`SELECT set_config('app.scope', $1, true), set_config('app.tenant_id', $2, true), set_config('app.user_id', $3, true)`,
		scope[0], scope[1], scope[2]); err != nil {
		tx.Rollback() //nolint:errcheck
		return nil, err
	}
	return tx, nil
}

// dropIdle closes the pooled connections that are not in use, which may be
// connected to a server that is no longer the primary.
func (s *Store) dropIdle() {
	s.db.SetMaxIdleConns(0)
	s.db.SetMaxIdleConns(maxIdleConns)
}

// pause waits for d, or returns the context's error.
func pause(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// connectError marks a failure to get a connection at all.
type connectError struct{ err error }

func (e connectError) Error() string { return e.err.Error() }
func (e connectError) Unwrap() error { return e.err }

// retryable reports whether err, from starting a transaction, is the kind
// that goes away by itself: a server that is down or restarting, or one that
// is no longer the primary. A wrong password, a missing database or a
// cancelled request are not.
func retryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var pe *pq.Error
	if errors.As(err, &pe) {
		switch pe.Code.Class() {
		case "08", "57": // connection exceptions; shutting down, cannot connect now
			return true
		}
		return pe.Code == "25006" // read-only transaction: a server that was demoted
	}
	var ce connectError
	if errors.As(err, &ce) {
		return true // not a refusal by the server above: no host was reachable or writable
	}
	var ne net.Error
	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.ErrUnexpectedEOF) || errors.As(err, &ne)
}

// Tx is a scoped transaction. Domain queries are methods on it.
type Tx struct {
	tx  *sql.Tx
	ctx context.Context
}

func (t *Tx) exec(q string, args ...any) (sql.Result, error) {
	res, err := t.tx.ExecContext(t.ctx, q, args...)
	return res, mapErr(err)
}

func (t *Tx) queryRow(q string, args ...any) *sql.Row { return t.tx.QueryRowContext(t.ctx, q, args...) }

func (t *Tx) query(q string, args ...any) (*sql.Rows, error) {
	return t.tx.QueryContext(t.ctx, q, args...)
}

// mustAffect turns "zero rows changed" into ErrNotFound.
func mustAffect(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case strings.Contains(err.Error(), "duplicate key value"):
		return ErrConflict
	}
	return err
}

// Migrate applies pending migrations in order. A Postgres advisory lock keeps
// concurrent instances from migrating at the same time.
func (s *Store) Migrate(ctx context.Context) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	const lockID = 0x6d61696c64 // "maild"
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, lockID); err != nil {
		return err
	}
	defer conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock($1)`, lockID) //nolint:errcheck

	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}

	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(files)
	for _, f := range files {
		version := strings.TrimSuffix(strings.TrimPrefix(f, "migrations/"), ".sql")
		var done bool
		if err := conn.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, version).Scan(&done); err != nil {
			return err
		}
		if done {
			continue
		}
		body, err := migrations.ReadFile(f)
		if err != nil {
			return err
		}
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			tx.Rollback() //nolint:errcheck
			return fmt.Errorf("migration %s: %w", version, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, version); err != nil {
			tx.Rollback() //nolint:errcheck
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}
