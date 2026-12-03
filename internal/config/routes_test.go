package config

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestParseInternalRoutes(t *testing.T) {
	routes, err := ParseInternalRoutes("traefik=10.0.0.2:443,relay=[fd00::2]:8443")
	if err != nil || len(routes) != 2 {
		t.Fatal(routes, err)
	}
	if a, ok := routes.Lookup("traefik"); !ok || a.String() != "10.0.0.2:443" {
		t.Fatal("lookup", a, ok)
	}
	if _, ok := routes.Lookup("missing"); ok {
		t.Fatal("unknown name resolved")
	}
	tail, err := ParseInternalRoutes("macmini=100.100.10.20:443,edge=100.64.0.1:443,v6=[fd7a:115c:a1e0::1]:443")
	if err != nil {
		t.Fatal("tailnet routes rejected", err)
	}
	if a, ok := tail.Lookup("v6"); !ok || a.String() != "[fd7a:115c:a1e0::1]:443" {
		t.Fatal("tailnet IPv6 lookup", a, ok)
	}
	if r, err := ParseInternalRoutes(""); err != nil || r != nil {
		t.Fatal("empty must disable", r, err)
	}
	for _, raw := range []string{
		"traefik=proxy.internal:443", "traefik=127.0.0.1:443", "traefik=169.254.169.254:80",
		"traefik=[::1]:443", "traefik=[fe80::1]:443", "traefik=1.1.1.1:443", "traefik=10.0.0.2:0",
		"traefik=10.000.0.2:443", "traefik=0.0.0.0:443", "traefik=10.0.0.2", "traefik=[::ffff:10.0.0.1]:443",
		"traefik=100.128.0.1:443", "traefik=100.63.255.255:443", "Traefik=10.0.0.2:443", "=10.0.0.2:443", "traefik", "traefik=",
		"a=10.0.0.2:443,a=10.0.0.3:443", "a=10.0.0.2:443,b=10.0.0.2:443", "a=10.0.0.2:443,",
		" traefik=10.0.0.2:443", "traefik=10.0.0.2:443 ", "traefik=[fd00::2%eth0]:443",
	} {
		if _, err := ParseInternalRoutes(raw); !errors.Is(err, ErrInternalRoutes) {
			t.Errorf("accepted %q", raw)
		}
	}
	many := []string{}
	for i := 1; i <= 17; i++ {
		many = append(many, fmt.Sprintf("r%d=10.0.0.%d:443", i, i))
	}
	if _, err := ParseInternalRoutes(strings.Join(many[:16], ",")); err != nil {
		t.Fatal("16 routes rejected", err)
	}
	if _, err := ParseInternalRoutes(strings.Join(many, ",")); err == nil {
		t.Fatal("too many routes accepted")
	}
}

func TestServerInternalRouteValidation(t *testing.T) {
	t.Setenv("TEST_STRICT_TOKEN", "client-token-long-enough")
	https := strings.Replace(strictBase, `"registry_version":2,`, `"registry_version":2,"https_allowlist":["https://mcp.example.test/mail/mcp"],`, 1)
	https = strings.Replace(https, `"url":"http://127.0.0.1:8081/mcp"`, `"url":"https://mcp.example.test/mail/mcp"`, 1)
	ok := strings.Replace(https, `"tools":{"echo":{}}`, `"internal_route":"traefik","tools":{"echo":{}}`, 1)
	// A name the environment does not define is a connection failure, not a document error.
	if _, err := Decode([]byte(ok)); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"loopback http": strings.Replace(strictBase, `"tools":{"echo":{}}`, `"internal_route":"traefik","tools":{"echo":{}}`, 1),
		"address value": strings.Replace(https, `"tools":{"echo":{}}`, `"internal_route":"10.0.0.2:443","tools":{"echo":{}}`, 1),
		"upper case":    strings.Replace(https, `"tools":{"echo":{}}`, `"internal_route":"Traefik","tools":{"echo":{}}`, 1),
		"field case":    strings.Replace(https, `"tools":{"echo":{}}`, `"Internal_Route":"traefik","tools":{"echo":{}}`, 1),
	} {
		if _, err := Decode([]byte(raw)); !errors.Is(err, ErrConfig) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
}
