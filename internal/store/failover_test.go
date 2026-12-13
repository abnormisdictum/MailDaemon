package store

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/lib/pq"
)

func TestRetryable(t *testing.T) {
	refused := &net.OpError{Op: "dial", Err: errors.New("connection refused")}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"cancelled request", context.Canceled, false},
		{"timed out request", context.DeadlineExceeded, false},
		{"server restarting", &pq.Error{Code: "57P01"}, true},
		{"cannot connect now", &pq.Error{Code: "57P03"}, true},
		{"connection failure", &pq.Error{Code: "08006"}, true},
		{"demoted to standby", &pq.Error{Code: "25006"}, true},
		{"wrong password", &pq.Error{Code: "28P01"}, false},
		{"no such database", &pq.Error{Code: "3D000"}, false},
		{"syntax error", &pq.Error{Code: "42601"}, false},
		{"bad connection", driver.ErrBadConn, true},
		{"cut off", io.ErrUnexpectedEOF, true},
		{"network error", refused, true},
		{"no host reachable or writable", connectError{errors.New("session is read-only")}, true},
		{"wrong password at connect", connectError{&pq.Error{Code: "28P01"}}, false},
		{"wrapped like the driver does", connectError{fmt.Errorf("could not connect: %w", errors.Join(refused))}, true},
		{"request cancelled at connect", connectError{context.Canceled}, false},
	}
	for _, c := range cases {
		if got := retryable(c.err); got != c.want {
			t.Errorf("%s: retryable = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestScopeSettings(t *testing.T) {
	got, err := SystemScope().settings()
	if err != nil || got != [3]string{"system", "", ""} {
		t.Fatalf("system: %v %v", got, err)
	}
	got, err = TenantScope("t1").settings()
	if err != nil || got != [3]string{"tenant", "t1", ""} {
		t.Fatalf("tenant: %v %v", got, err)
	}
	got, err = UserScope("t1", "u1").settings()
	if err != nil || got != [3]string{"user", "t1", "u1"} {
		t.Fatalf("user: %v %v", got, err)
	}
	if _, err := TenantScope("").settings(); err == nil {
		t.Fatal("a tenant scope without a tenant must be refused")
	}
}

func TestPause(t *testing.T) {
	if err := pause(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := pause(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled wait must end at once, got %v", err)
	}
}

// A database that is down must give ErrUnavailable after a few attempts, not
// hang or fail with a bare driver error.
func TestBeginGivesUpWithErrUnavailable(t *testing.T) {
	st, err := newStore("host='127.0.0.1' port='1' user='x' password='x' dbname='x' sslmode='disable' connect_timeout='1'")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	start := time.Now()
	err = st.Tx(context.Background(), SystemScope(), func(*Tx) error { return nil })
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v, want ErrUnavailable", err)
	}
	if d := time.Since(start); d > 15*time.Second {
		t.Fatalf("took %s", d)
	}
}

// The first server is down; the app must carry on with the second.
func TestOpenSkipsAServerThatIsDown(t *testing.T) {
	dsn := testDSN(t)
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	cfg, err := pq.NewConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	both := fmt.Sprintf("host='127.0.0.1,%s' port='1,%d' user='%s' password='%s' dbname='%s' sslmode='disable' target_session_attrs='read-write' connect_timeout='2'",
		cfg.Host, cfg.Port, cfg.User, cfg.Password, cfg.Database)
	st, err := Open(context.Background(), both)
	if err != nil {
		t.Fatalf("the second server is up: %v", err)
	}
	st.Close()
}

func testDSN(t *testing.T) string {
	t.Helper()
	return os.Getenv("TEST_DATABASE_URL")
}
