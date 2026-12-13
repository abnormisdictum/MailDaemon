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

// Hosts returns the database servers in the order they are tried. A
// single value is the usual case; several, separated by commas, are the
// members of a replicated cluster, and the app uses whichever is the primary.
func (d DB) Hosts() []string { return splitList(d.Host) }

// Ports returns one port for every host.
func (d DB) Ports() []string {
	ports := splitList(d.Port)
	n := len(d.Hosts())
	if len(ports) == 1 {
		for len(ports) < n {
			ports = append(ports, ports[0])
		}
	}
	return ports
}

// Addr returns host:port of the first server.
func (d DB) Addr() string {
	h, p := d.Hosts(), d.Ports()
	if len(h) == 0 || len(p) == 0 {
		return net.JoinHostPort(d.Host, d.Port)
	}
	return net.JoinHostPort(h[0], p[0])
}

// Clustered reports whether more than one database server is configured.
func (d DB) Clustered() bool { return len(d.Hosts()) > 1 }

// UnverifiedTLS reports whether the connection may be unencrypted or may go
// to an impostor, which matters most when the servers are on other machines.
func (d DB) UnverifiedTLS() bool { return d.SSLMode == "disable" || d.SSLMode == "prefer" }

// DSN returns a key/value connection string with every value quoted. It
// lists all servers and asks for the one that accepts writes, so a failover
// to a standby needs no change here.
func (d DB) DSN() string {
	pairs := [][2]string{
		{"host", strings.Join(d.Hosts(), ",")},
		{"port", strings.Join(d.Ports(), ",")},
		{"user", d.User},
		{"password", d.Password},
		{"dbname", d.Name},
		{"sslmode", d.SSLMode},
		{"target_session_attrs", "read-write"},
		{"connect_timeout", "5"},
	}
	parts := make([]string, len(pairs))
	for i, kv := range pairs {
		parts[i] = kv[0] + "=" + quoteDSN(kv[1])
	}
	return strings.Join(parts, " ")
}

var dsnEscaper = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

func quoteDSN(v string) string { return "'" + dsnEscaper.Replace(v) + "'" }

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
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
	errs = append(errs, c.DB.validateServers()...)
	switch c.DB.SSLMode {
	case "disable", "prefer", "require", "verify-ca", "verify-full":
	default:
		errs = append(errs, fmt.Errorf("MAILDAEMON_DB_SSLMODE: unsupported value %q", c.DB.SSLMode))
	}
	return errors.Join(errs...)
}

// validateServers checks the host and port lists.
func (d DB) validateServers() []error {
	var errs []error
	hosts, ports := splitList(d.Host), splitList(d.Port)
	if len(hosts) == 0 {
		errs = append(errs, errors.New("MAILDAEMON_DB_HOST: no host given"))
	}
	for _, p := range ports {
		if !validPort(p) {
			errs = append(errs, fmt.Errorf("MAILDAEMON_DB_PORT: invalid port %q", p))
		}
	}
	if len(ports) == 0 {
		errs = append(errs, errors.New("MAILDAEMON_DB_PORT: no port given"))
	}
	if len(ports) > 1 && len(ports) != len(hosts) {
		errs = append(errs, errors.New("MAILDAEMON_DB_PORT: give one port for all hosts, or one for each"))
	}
	return errs
}

func validPort(p string) bool {
	n, err := strconv.Atoi(p)
	return err == nil && n > 0 && n < 65536
}
