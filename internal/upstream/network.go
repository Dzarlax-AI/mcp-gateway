package upstream

import (
	"context"
	"crypto/x509"
	"net"
	"net/netip"
	"sync/atomic"
	"time"

	"mcp-gateway/internal/config"
)

var deniedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2001::/23"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("100::/64"),
}

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range deniedPrefixes {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// Resolve once and dial the validated IP; the TLS hostname remains the endpoint hostname.
func publicDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, e := net.SplitHostPort(address)
	if e != nil || port != "443" {
		return nil, ErrUpstream
	}
	ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if e != nil || len(ips) == 0 {
		return nil, ErrUpstream
	}
	for _, ip := range ips {
		if !publicIP(ip) {
			return nil, ErrUpstream
		}
	}
	dialer := net.Dialer{Timeout: 10 * time.Second}
	for _, ip := range ips {
		c, e := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if e == nil {
			return c, nil
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, ErrUpstream
}

// internalRoutes is set once at startup from the deployment environment and read on
// every connection, so a route name always resolves against the running process.
var internalRoutes atomic.Pointer[config.InternalRoutes]

// testRootCAs lets tests trust a synthetic TLS server. It is nil in production,
// where the system roots verify the endpoint host name.
var testRootCAs *x509.CertPool

// ConfigureInternalRoutes parses the operator-controlled route list. An invalid
// list is rejected as a whole; an empty list disables internal routes.
func ConfigureInternalRoutes(raw string) error {
	routes, err := config.ParseInternalRoutes(raw)
	if err != nil {
		return err
	}
	internalRoutes.Store(&routes)
	return nil
}

// InternalRoutes returns the routes the deployment defines.
func InternalRoutes() config.InternalRoutes {
	if r := internalRoutes.Load(); r != nil {
		return append(config.InternalRoutes(nil), (*r)...)
	}
	return nil
}

func lookupRoute(name string) (netip.AddrPort, bool) {
	r := internalRoutes.Load()
	if r == nil {
		return netip.AddrPort{}, false
	}
	return r.Lookup(name)
}

// pinnedDial connects to one exact operator-defined address instead of resolving
// the endpoint host. The TLS layer above still sends and verifies that host name.
func pinnedDial(addr netip.AddrPort, expectedHost string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if address != net.JoinHostPort(expectedHost, "443") {
			return nil, ErrUpstream
		}
		dialer := net.Dialer{Timeout: 10 * time.Second}
		c, err := dialer.DialContext(ctx, network, addr.String())
		if err != nil {
			return nil, ErrUpstream
		}
		return c, nil
	}
}
