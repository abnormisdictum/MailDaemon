package mailclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// POP3 is a minimal POP3 client. It never deletes messages from the server.
type POP3 struct {
	conn net.Conn
	r    *bufio.Reader
}

// DialPOP3 connects, upgrades with STLS if requested and reads the greeting.
func DialPOP3(ctx context.Context, d Dialer, ep Endpoint) (*POP3, error) {
	conn, err := d.dialSecurity(ctx, ep)
	if err != nil {
		return nil, err
	}
	c := &POP3{conn: conn, r: bufio.NewReaderSize(conn, 64<<10)}
	if _, err := c.status(); err != nil {
		conn.Close()
		return nil, fmt.Errorf("no POP3 greeting: %w", err)
	}
	if ep.Security == SecuritySTARTTLS {
		if _, err := c.cmd("STLS"); err != nil {
			conn.Close()
			return nil, fmt.Errorf("server does not support STLS (STARTTLS): %w", err)
		}
		tc, err := upgradeTLS(ctx, conn, ep.Host)
		if err != nil {
			return nil, err
		}
		c.conn, c.r = tc, bufio.NewReaderSize(tc, 64<<10)
	}
	return c, nil
}

// Close sends QUIT and closes the connection.
func (c *POP3) Close() error {
	_ = c.conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = c.cmd("QUIT")
	return c.conn.Close()
}

// Login authenticates with USER and PASS.
func (c *POP3) Login(user, pass string) error {
	if err := noCRLF("username", user); err != nil {
		return err
	}
	if err := noCRLF("password", pass); err != nil {
		return err
	}
	if _, err := c.cmd("USER " + user); err != nil {
		return fmt.Errorf("sign-in failed: %w", err)
	}
	if _, err := c.cmd("PASS " + pass); err != nil {
		return fmt.Errorf("sign-in failed: %w", err)
	}
	return nil
}

// Authenticate signs in with XOAUTH2 when ep has a token, else with USER/PASS.
func (c *POP3) Authenticate(ep Endpoint) error {
	if ep.OAuthToken == "" {
		return c.Login(ep.Username, ep.Password)
	}
	if err := noCRLF("username", ep.Username); err != nil {
		return err
	}
	line, err := c.raw("AUTH XOAUTH2")
	if err != nil {
		return err
	}
	if !strings.HasPrefix(line, "+") || strings.HasPrefix(line, "+OK") {
		return fmt.Errorf("sign-in failed: server does not accept XOAUTH2 (%s)", line)
	}
	line, err = c.raw(base64.StdEncoding.EncodeToString(xoauth2(ep.Username, ep.OAuthToken)))
	if err != nil {
		return err
	}
	if strings.HasPrefix(line, "+OK") {
		return nil
	}
	if strings.HasPrefix(line, "+") { // error details; finish the exchange
		line, _ = c.raw("")
	}
	return fmt.Errorf("sign-in failed: server said: %s", line)
}

func (c *POP3) raw(line string) (string, error) {
	if _, err := c.conn.Write([]byte(line + "\r\n")); err != nil {
		return "", err
	}
	resp, err := c.r.ReadString('\n')
	return strings.TrimRight(resp, "\r\n"), err
}

// Dele marks a message for deletion; it is removed when the session ends with QUIT.
func (c *POP3) Dele(n int) error {
	_, err := c.cmd("DELE " + strconv.Itoa(n))
	return err
}

// PopMessage is one entry of UIDL.
type PopMessage struct {
	Number int
	UIDL   string
}

// UIDL lists every message with its unique id.
func (c *POP3) UIDL() ([]PopMessage, error) {
	if _, err := c.cmd("UIDL"); err != nil {
		return nil, fmt.Errorf("server does not support UIDL, which is required to download safely: %w", err)
	}
	data, err := c.multiline(16 << 20)
	if err != nil {
		return nil, err
	}
	var out []PopMessage
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		n, err := strconv.Atoi(f[0])
		if err == nil {
			out = append(out, PopMessage{Number: n, UIDL: f[1]})
		}
	}
	return out, nil
}

// Size returns a message's size in bytes.
func (c *POP3) Size(n int) (int64, error) {
	line, err := c.cmd("LIST " + strconv.Itoa(n))
	if err != nil {
		return 0, err
	}
	f := strings.Fields(line)
	if len(f) < 2 {
		return 0, fmt.Errorf("unexpected LIST reply %q", line)
	}
	return strconv.ParseInt(f[1], 10, 64)
}

// Retr downloads a message's exact bytes (dot-stuffing removed).
func (c *POP3) Retr(n int, maxBytes int64) ([]byte, error) {
	if _, err := c.cmd("RETR " + strconv.Itoa(n)); err != nil {
		return nil, err
	}
	return c.multiline(maxBytes)
}

func (c *POP3) cmd(line string) (string, error) {
	if _, err := c.conn.Write([]byte(line + "\r\n")); err != nil {
		return "", err
	}
	return c.status()
}

func (c *POP3) status() (string, error) {
	line, err := c.r.ReadString('\n')
	if err != nil {
		return "", err
	}
	line = strings.TrimRight(line, "\r\n")
	if strings.HasPrefix(line, "+OK") {
		return strings.TrimSpace(strings.TrimPrefix(line, "+OK")), nil
	}
	return "", errors.New("server said: " + line)
}

// multiline reads a dot-terminated response, keeping line endings as sent.
func (c *POP3) multiline(maxBytes int64) ([]byte, error) {
	var buf bytes.Buffer
	for {
		line, err := c.r.ReadBytes('\n')
		if err != nil {
			return nil, err
		}
		trimmed := bytes.TrimRight(line, "\r\n")
		if len(trimmed) == 1 && trimmed[0] == '.' {
			return buf.Bytes(), nil
		}
		if len(line) > 0 && line[0] == '.' {
			line = line[1:]
		}
		if maxBytes > 0 && int64(buf.Len()+len(line)) > maxBytes+(64<<10) {
			return nil, ErrTooLarge
		}
		buf.Write(line)
	}
}
