package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestDefaults(t *testing.T) {
	c, err := Source{Getenv: env(nil)}.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":8080" || c.DataDir != "/data" || c.DB.Addr() != "db:5432" || c.DB.Configured() {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestEnvBeatsSecretFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "maildaemon_db_password"), []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	c, err := Source{Getenv: env(nil), SecretsDir: dir}.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DB.Password != "from-file" {
		t.Fatalf("secret file: got %q", c.DB.Password)
	}

	c, err = Source{Getenv: env(map[string]string{"MAILDAEMON_DB_PASSWORD": "from-env"}), SecretsDir: dir}.Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DB.Password != "from-env" {
		t.Fatalf("env: got %q", c.DB.Password)
	}
}

func TestValidation(t *testing.T) {
	cases := map[string]string{
		"MAILDAEMON_LISTEN":     "8080",
		"MAILDAEMON_DATA_DIR":   "relative/path",
		"MAILDAEMON_DB_PORT":    "99999",
		"MAILDAEMON_DB_SSLMODE": "allow-anything",
	}
	for key, val := range cases {
		if _, err := (Source{Getenv: env(map[string]string{key: val})}).Load(); err == nil {
			t.Errorf("%s=%q: expected an error", key, val)
		}
	}
}

func load(t *testing.T, m map[string]string) Config {
	t.Helper()
	c, err := Source{Getenv: env(m)}.Load()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestDSNQuotesEveryValue(t *testing.T) {
	c := load(t, map[string]string{"MAILDAEMON_DB_PASSWORD": `p'a\ss word`})
	want := `host='db' port='5432' user='maildaemon' password='p\'a\\ss word' dbname='maildaemon' sslmode='prefer' target_session_attrs='read-write' connect_timeout='5'`
	if got := c.DB.DSN(); got != want {
		t.Fatalf("DSN:\n got %s\nwant %s", got, want)
	}
}

func TestSeveralServers(t *testing.T) {
	c := load(t, map[string]string{"MAILDAEMON_DB_HOST": "a, b ,c", "MAILDAEMON_DB_PORT": "5432"})
	if !c.DB.Clustered() || len(c.DB.Hosts()) != 3 {
		t.Fatalf("hosts: %v", c.DB.Hosts())
	}
	if got := strings.Join(c.DB.Ports(), ","); got != "5432,5432,5432" {
		t.Fatalf("one port should apply to every host, got %s", got)
	}
	if !strings.Contains(c.DB.DSN(), "host='a,b,c' port='5432,5432,5432'") {
		t.Fatalf("DSN: %s", c.DB.DSN())
	}
	c = load(t, map[string]string{"MAILDAEMON_DB_HOST": "a,b", "MAILDAEMON_DB_PORT": "5432,5433"})
	if got := c.DB.Addr(); got != "a:5432" {
		t.Fatalf("Addr: %s", got)
	}
}

func TestServerListValidation(t *testing.T) {
	bad := []map[string]string{
		{"MAILDAEMON_DB_HOST": "a,b,c", "MAILDAEMON_DB_PORT": "5432,5433"},
		{"MAILDAEMON_DB_HOST": "a,b", "MAILDAEMON_DB_PORT": "5432,70000"},
		{"MAILDAEMON_DB_HOST": " , "},
	}
	for _, m := range bad {
		if _, err := (Source{Getenv: env(m)}).Load(); err == nil {
			t.Errorf("%v: expected an error", m)
		}
	}
}

func TestUnverifiedTLS(t *testing.T) {
	for mode, want := range map[string]bool{"disable": true, "prefer": true, "require": false, "verify-ca": false, "verify-full": false} {
		if got := (DB{SSLMode: mode}).UnverifiedTLS(); got != want {
			t.Errorf("%s: got %v", mode, got)
		}
	}
}
