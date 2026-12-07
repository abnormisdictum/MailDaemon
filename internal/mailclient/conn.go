// Package mailclient implements the IMAP, POP3 and SMTP client sides that
// MailDaemon needs, using only the Go standard library.
package mailclient

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// Security is how a connection is protected.
const (
	SecurityTLS      = "tls"      // TLS from the first byte (IMAPS 993, POP3S 995, SMTPS 465)
	SecuritySTARTTLS = "starttls" // plain connection upgraded with STARTTLS / STLS
	SecurityNone     = "none"     // unencrypted; passwords are refused
)

// Endpoint is a server and the credentials for it.
type Endpoint struct {
	Host     string
	Port     int
	Security string
	Username string
	Password string
	// OAuthToken, when set, signs in with SASL XOAUTH2 (Microsoft) instead
	// of the password.
	OAuthToken string
}

// xoauth2 returns the SASL XOAUTH2 initial response.
func xoauth2(user, token string) []byte {
	return []byte("user=" + user + "\x01auth=Bearer " + token + "\x01\x01")
}

// Dialer opens connections. It refuses loopback and link-local addresses
// (which would reach MailDaemon's own host or cloud metadata services), and
// private network addresses unless AllowPrivate is set.
type Dialer struct {
	AllowPrivate  bool
	Timeout       time.Duration // connect timeout; default 20s
	IdleTimeout   time.Duration // per read/write; default 90s
	AllowLoopback bool          // tests only; never set in production
}

var cgnat = mustCIDR("100.64.0.0/10")

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

func (d Dialer) checkIP(ip net.IP) error {
	switch {
	case ip.IsLoopback() && !d.AllowLoopback, ip.IsUnspecified(), ip.IsLinkLocalUnicast(),
		ip.IsLinkLocalMulticast(), ip.IsMulticast(), ip.IsInterfaceLocalMulticast():
		return fmt.Errorf("address %s is not allowed", ip)
	case (ip.IsPrivate() || cgnat.Contains(ip)) && !d.AllowPrivate && !(ip.IsLoopback() && d.AllowLoopback):
		return fmt.Errorf("address %s is on a private network; a platform administrator can allow private mail servers in System settings", ip)
	}
	return nil
}

// dial connects to host:port over TCP, checking every resolved address.
func (d Dialer) dial(ctx context.Context, host string, port int) (net.Conn, error) {
	if host == "" || port < 1 || port > 65535 {
		return nil, errors.New("server address is incomplete")
	}
	timeout := d.Timeout
	if timeout == 0 {
		timeout = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("cannot resolve %s: %w", host, err)
	}
	var lastErr error
	for _, ip := range ips {
		if err := d.checkIP(ip.IP); err != nil {
			lastErr = err
			continue
		}
		var nd net.Dialer
		c, err := nd.DialContext(ctx, "tcp", net.JoinHostPort(ip.IP.String(), strconv.Itoa(port)))
		if err == nil {
			idle := d.IdleTimeout
			if idle == 0 {
				idle = 90 * time.Second
			}
			return &idleConn{Conn: c, idle: idle}, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no address found for %s", host)
	}
	return nil, lastErr
}

// dialSecurity connects and, for SecurityTLS, completes the TLS handshake.
func (d Dialer) dialSecurity(ctx context.Context, ep Endpoint) (net.Conn, error) {
	switch ep.Security {
	case SecurityTLS, SecuritySTARTTLS, SecurityNone:
	default:
		return nil, fmt.Errorf("unknown security mode %q", ep.Security)
	}
	c, err := d.dial(ctx, ep.Host, ep.Port)
	if err != nil {
		return nil, err
	}
	if ep.Security == SecurityTLS {
		return upgradeTLS(ctx, c, ep.Host)
	}
	return c, nil
}

func tlsConfig(host string) *tls.Config {
	return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
}

func upgradeTLS(ctx context.Context, c net.Conn, host string) (net.Conn, error) {
	tc := tls.Client(c, tlsConfig(host))
	hctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := tc.HandshakeContext(hctx); err != nil {
		c.Close()
		return nil, fmt.Errorf("TLS handshake with %s failed: %w", host, err)
	}
	return tc, nil
}

// idleConn fails a read or write that makes no progress for idle.
type idleConn struct {
	net.Conn
	idle time.Duration
}

func (c *idleConn) Read(b []byte) (int, error) {
	_ = c.Conn.SetDeadline(time.Now().Add(c.idle))
	return c.Conn.Read(b)
}

func (c *idleConn) Write(b []byte) (int, error) {
	_ = c.Conn.SetDeadline(time.Now().Add(c.idle))
	return c.Conn.Write(b)
}

// noCRLF rejects values that could inject protocol commands.
func noCRLF(label, s string) error {
	if strings.ContainsAny(s, "\r\n\x00") {
		return fmt.Errorf("%s contains a line break or NUL character", label)
	}
	return nil
}

// ErrTooLarge is returned when a message exceeds the configured size limit.
var ErrTooLarge = errors.New("message is larger than the configured limit")
