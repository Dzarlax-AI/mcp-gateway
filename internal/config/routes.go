package config

import (
	"errors"
	"net/netip"
	"regexp"
	"strings"
)

// InternalRoutesEnv names the operator-controlled list of internal routes.
const InternalRoutesEnv = "GATEWAY_UPSTREAM_INTERNAL_ROUTES"

// ErrInternalRoutes reports an invalid internal route list. It never echoes the value.
var ErrInternalRoutes = errors.New(InternalRoutesEnv + " must list name=private-or-tailnet-ip:port entries")

var routeName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ValidRouteName reports whether name can identify an internal route.
func ValidRouteName(name string) bool { return routeName.MatchString(name) }

// InternalRoute is one exact private dial address that an HTTPS upstream may use
// instead of its public DNS answer. TLS still verifies the endpoint host name.
type InternalRoute struct {
	Name string
	Addr netip.AddrPort
}

// InternalRoutes is an immutable, ordered list parsed from the deployment.
type InternalRoutes []InternalRoute

// Lookup returns the address defined for name.
func (r InternalRoutes) Lookup(name string) (netip.AddrPort, bool) {
	for _, route := range r {
		if route.Name == name {
			return route.Addr, true
		}
	}
	return netip.AddrPort{}, false
}

// tailnetPrefixes are the Tailscale address ranges (CGNAT IPv4 and the Tailscale
// ULA IPv6 prefix). They are private to the tailnet but not covered by IsPrivate.
var tailnetPrefixes = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}

func tailnetAddr(ip netip.Addr) bool {
	for _, p := range tailnetPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// ValidRouteAddr permits only canonical private or Tailscale literals: no host
// names, loopback, link-local, unspecified or IPv4-mapped forms, and a nonzero port.
func ValidRouteAddr(raw string) (netip.AddrPort, bool) {
	ap, err := netip.ParseAddrPort(raw)
	if err != nil || ap.String() != raw || ap.Port() == 0 {
		return netip.AddrPort{}, false
	}
	ip := ap.Addr()
	if ip.Is4In6() || ip.Zone() != "" || !(ip.IsPrivate() || tailnetAddr(ip)) || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
		return netip.AddrPort{}, false
	}
	return ap, true
}

// ParseInternalRoutes parses "name=ip:port[,name=ip:port...]". Empty input disables
// internal routes. Names and addresses must each be unique.
func ParseInternalRoutes(raw string) (InternalRoutes, error) {
	if raw == "" {
		return nil, nil
	}
	if len(raw) > 4096 {
		return nil, ErrInternalRoutes
	}
	out := InternalRoutes{}
	names, addrs := map[string]bool{}, map[netip.AddrPort]bool{}
	for _, item := range strings.Split(raw, ",") {
		name, addr, ok := strings.Cut(item, "=")
		if !ok || !ValidRouteName(name) || names[name] {
			return nil, ErrInternalRoutes
		}
		ap, ok := ValidRouteAddr(addr)
		if !ok || addrs[ap] {
			return nil, ErrInternalRoutes
		}
		names[name], addrs[ap] = true, true
		out = append(out, InternalRoute{Name: name, Addr: ap})
	}
	if len(out) > 16 {
		return nil, ErrInternalRoutes
	}
	return out, nil
}
