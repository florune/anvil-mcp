package netops

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"path"
	"strings"
)

// hostPolicy decides which hosts http_request may reach. Loopback, private
// (RFC 1918 / ULA) and link-local addresses are always allowed; anything else
// must match net.allow_hosts. Names are resolved and every address checked so
// that a public-looking name pointing at an internal address is still treated
// by address, and an allow-listed name is honoured as configured.
type hostPolicy struct {
	allow []string
}

func newHostPolicy(allow []string) *hostPolicy {
	p := &hostPolicy{}
	for _, a := range allow {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "" {
			p.allow = append(p.allow, a)
		}
	}
	return p
}

func (p *hostPolicy) allowAll() bool {
	for _, a := range p.allow {
		if a == "*" {
			return true
		}
	}
	return false
}

func (p *hostPolicy) nameAllowed(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	for _, a := range p.allow {
		if a == "*" || a == h {
			return true
		}
		if ok, _ := path.Match(a, h); ok {
			return true
		}
	}
	return false
}

func internalAddr(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsUnspecified()
}

// check returns nil if host may be contacted; resolved addresses are checked
// unless the name itself is allow-listed.
func (p *hostPolicy) check(ctx context.Context, host string) error {
	host = strings.Trim(host, "[]")
	if p.allowAll() || p.nameAllowed(host) {
		return nil
	}
	if a, err := netip.ParseAddr(host); err == nil {
		if internalAddr(a) {
			return nil
		}
		return p.blocked(host)
	}
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return nil
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return fmt.Errorf("resolve %s: %v", host, err)
	}
	for _, a := range addrs {
		if !internalAddr(a) {
			return p.blocked(host)
		}
	}
	return nil
}

func (p *hostPolicy) blocked(host string) error {
	return &blockedError{host: host}
}

type blockedError struct{ host string }

func (e *blockedError) Error() string {
	return fmt.Sprintf("host %s is not allowed: http_request only reaches localhost and private-network addresses unless the host is listed in net.allow_hosts", e.host)
}
