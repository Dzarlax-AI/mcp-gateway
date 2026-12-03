package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func nodeConfig(s Server) Config {
	return Config{RegistryVersion: 2, HTTPSAllowlist: []string{"https://node.example.test/mcp"},
		Servers: map[string]Server{"mac": s}, Principals: map[string]Principal{"test": {ToolAllowlist: map[string][]string{}, AccessPolicy: "legacy_shared", TokenEnv: "TEST_CLIENT_TOKEN"}}}
}

func TestNodeModeValidation(t *testing.T) {
	t.Setenv("TEST_CLIENT_TOKEN", "client-token-long-enough")
	pin := strings.Repeat("ab", 32)
	ok := Server{URL: "https://node.example.test/mcp", InternalRoute: "node", TLSServerSPKISHA256: pin, TLSClientAuth: true, Tools: map[string]Tool{}}
	if err := (func() error { c := nodeConfig(ok); return c.Validate() })(); err != nil {
		t.Fatal(err)
	}
	plain := Server{URL: "https://node.example.test/mcp", Tools: map[string]Tool{}}
	routeOnly := plain
	routeOnly.InternalRoute = "node"
	for name, s := range map[string]Server{"none": plain, "route only": routeOnly} {
		c := nodeConfig(s)
		if err := c.Validate(); err != nil {
			t.Fatal(name, err)
		}
	}
	mut := func(f func(*Server)) Server { s := ok; f(&s); return s }
	for name, s := range map[string]Server{
		"pin only":      mut(func(s *Server) { s.TLSClientAuth = false; s.InternalRoute = "" }),
		"client only":   mut(func(s *Server) { s.TLSServerSPKISHA256 = ""; s.InternalRoute = "" }),
		"no route":      mut(func(s *Server) { s.InternalRoute = "" }),
		"pin no client": mut(func(s *Server) { s.TLSClientAuth = false }),
		"client no pin": mut(func(s *Server) { s.TLSServerSPKISHA256 = "" }),
		"uppercase":     mut(func(s *Server) { s.TLSServerSPKISHA256 = strings.ToUpper(pin) }),
		"short":         mut(func(s *Server) { s.TLSServerSPKISHA256 = pin[:62] }),
		"non hex":       mut(func(s *Server) { s.TLSServerSPKISHA256 = strings.Repeat("zz", 32) }),
		"http url":      mut(func(s *Server) { s.URL = "http://127.0.0.1:1/mcp" }),
	} {
		c := nodeConfig(s)
		if c.Validate() == nil {
			t.Fatal("accepted:", name)
		}
	}
}

func TestServerWithoutNodeFieldsMarshalsUnchanged(t *testing.T) {
	b, err := json.Marshal(Server{URL: "https://x.example.test/mcp", Tools: map[string]Tool{}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "tls_") {
		t.Fatal(string(b))
	}
}
