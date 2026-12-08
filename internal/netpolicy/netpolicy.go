// Package netpolicy limits where outgoing HTTP requests to addresses that
// organizations configure (identity providers, push gateways) may connect,
// so they cannot reach MailDaemon's own host or, unless allowed, the
// private network around it.
package netpolicy

import (
	"fmt"
	"net"
	"net/http"
	"syscall"
	"time"
)

// Policy says which addresses may be reached.
type Policy struct {
	AllowPrivate  bool // private networks (and, by convention, plain http:// there)
	AllowLoopback bool // tests only
}

var cgnat = &net.IPNet{IP: net.IP{100, 64, 0, 0}, Mask: net.CIDRMask(10, 32)}

// CheckIP refuses loopback, link-local, multicast and unspecified
// addresses always, and private ones unless allowed.
func (p Policy) CheckIP(ip net.IP) error {
	switch {
	case ip.IsLoopback() && p.AllowLoopback:
		return nil
	case ip.IsLoopback(), ip.IsUnspecified(), ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(),
		ip.IsMulticast(), ip.IsInterfaceLocalMulticast():
		return fmt.Errorf("address %s is not allowed", ip)
	case (ip.IsPrivate() || cgnat.Contains(ip)) && !p.AllowPrivate:
		return fmt.Errorf("address %s is on a private network, which a platform administrator has not allowed", ip)
	}
	return nil
}

// Transport connects only where the policy allows, checked on the resolved
// address of every connection, so DNS cannot be used to get around it. It
// ignores proxy settings from the environment.
func (p Policy) Transport() *http.Transport {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip := net.ParseIP(host)
		if ip == nil {
			return fmt.Errorf("bad address %s", host)
		}
		return p.CheckIP(ip)
	}}
	return &http.Transport{Proxy: nil, DialContext: dialer.DialContext, ForceAttemptHTTP2: true,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 10 * time.Second, MaxIdleConns: 20, IdleConnTimeout: time.Minute}
}
