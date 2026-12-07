// Package config loads the bootstrap settings MailDaemon needs before it can
// reach its database. Everything else is configured through the admin API and
// stored in the database.
//
// Each value is read from the environment variable MAILDAEMON_<KEY>, then from
// the file <secrets dir>/maildaemon_<key> (Docker secrets), then a default.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// DefaultSecretsDir is where Docker mounts secrets.
const DefaultSecretsDir = "/run/secrets"

// Config holds the bootstrap settings.
type Config struct {
	Listen  string // HTTP listen address, e.g. ":8080"
	DataDir string // writable directory for the bootstrap file and key material
	DB      DB
}

// DB holds the database connection settings.
type DB struct {
	Host     string
	Port     string
	Name     string
	User     string
	Password string
	SSLMode  string
}

// Addr returns host:port.
func (d DB) Addr() string { return net.JoinHostPort(d.Host, d.Port) }

// DSN returns a postgres:// URL with every part escaped.
func (d DB) DSN() string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(d.User, d.Password),
		Host:     d.Addr(),
		Path:     "/" + d.Name,
		RawQuery: url.Values{"sslmode": {d.SSLMode}}.Encode(),
	}
	return u.String()
}

// Configured reports whether enough is set to attempt a connection.
func (d DB) Configured() bool { return d.Password != "" }

// Source is where values are read from. It exists so tests can replace it.
type Source struct {
	Getenv     func(string) string
	SecretsDir string
}

// Load reads the configuration from the process environment and Docker secrets.
func Load() (Config, error) {
	return Source{Getenv: os.Getenv, SecretsDir: DefaultSecretsDir}.Load()
}

// Load reads and validates the configuration.
func (s Source) Load() (Config, error) {
	c := Config{
		Listen:  s.get("LISTEN", ":8080"),
		DataDir: s.get("DATA_DIR", "/data"),
		DB: DB{
			Host:     s.get("DB_HOST", "db"),
			Port:     s.get("DB_PORT", "5432"),
			Name:     s.get("DB_NAME", "maildaemon"),
			User:     s.get("DB_USER", "maildaemon"),
			Password: s.get("DB_PASSWORD", ""),
			SSLMode:  s.get("DB_SSLMODE", "prefer"),
		},
	}
	return c, c.validate()
}

func (s Source) get(key, def string) string {
	name := "MAILDAEMON_" + key
	if v := s.Getenv(name); v != "" {
		return v
	}
	if s.SecretsDir != "" {
		b, err := os.ReadFile(filepath.Join(s.SecretsDir, strings.ToLower(name)))
		if err == nil {
			if v := strings.TrimRight(string(b), "\r\n"); v != "" {
				return v
			}
		}
	}
	return def
}

func (c Config) validate() error {
	var errs []error
	if _, port, err := net.SplitHostPort(c.Listen); err != nil {
		errs = append(errs, fmt.Errorf("MAILDAEMON_LISTEN: %w", err))
	} else if !validPort(port) {
		errs = append(errs, fmt.Errorf("MAILDAEMON_LISTEN: invalid port %q", port))
	}
	if !filepath.IsAbs(c.DataDir) {
		errs = append(errs, fmt.Errorf("MAILDAEMON_DATA_DIR: must be an absolute path, got %q", c.DataDir))
	}
	if !validPort(c.DB.Port) {
		errs = append(errs, fmt.Errorf("MAILDAEMON_DB_PORT: invalid port %q", c.DB.Port))
	}
	switch c.DB.SSLMode {
	case "disable", "prefer", "require", "verify-ca", "verify-full":
	default:
		errs = append(errs, fmt.Errorf("MAILDAEMON_DB_SSLMODE: unsupported value %q", c.DB.SSLMode))
	}
	return errors.Join(errs...)
}

func validPort(p string) bool {
	n, err := strconv.Atoi(p)
	return err == nil && n > 0 && n < 65536
}
