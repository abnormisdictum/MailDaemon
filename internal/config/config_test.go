package config

import (
	"os"
	"path/filepath"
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
