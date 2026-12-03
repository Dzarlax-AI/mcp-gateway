package node

import (
	"crypto/ecdsa"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func (f *fixture) assertNothingStarted(t *testing.T, what string) {
	t.Helper()
	for n, c := range f.starts {
		if c.Load() != 0 {
			t.Fatalf("%s: child %s was started", what, n)
		}
	}
	if f.sup.Running() != 0 {
		t.Fatalf("%s: processes running", what)
	}
}

func TestChannelRejects(t *testing.T) {
	other := genKey(t)
	cases := []struct {
		name  string
		setup func(f *fixture)
		opts  clientOpts
	}{
		{"wrong tag", func(f *fixture) { f.ident.set("nodeGATEWAY", []string{"tag:other"}, nil) }, clientOpts{token: testToken}},
		{"no tags", func(f *fixture) { f.ident.set("nodeGATEWAY", nil, nil) }, clientOpts{token: testToken}},
		{"wrong node id", func(f *fixture) { f.ident.set("nodeOTHER", []string{"tag:mcp-gateway"}, nil) }, clientOpts{token: testToken}},
		{"whois error", func(f *fixture) { f.ident.set("", nil, errors.New("boom")) }, clientOpts{token: testToken}},
		{"missing client cert", nil, clientOpts{token: testToken, noCert: true}},
		{"wrong client spki", nil, clientOpts{token: testToken, key: other}},
		{"tls 1.2 client", nil, clientOpts{token: testToken, maxTLS: 0x0303}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, nil)
			f.serve()
			if c.setup != nil {
				c.setup(f)
			}
			_, _, err := f.get(f.httpClient(c.opts), "/manifest")
			if err == nil {
				t.Fatal("request unexpectedly succeeded")
			}
			// No HTTP request reached the handler, so the bearer token was never received.
			if f.hits.Load() != 0 {
				t.Fatalf("handler invoked %d times", f.hits.Load())
			}
			f.assertNothingStarted(t, c.name)
			if _, err := f.mcpSession("alpha", c.opts); err == nil {
				t.Fatal("mcp session unexpectedly established")
			}
			if f.hits.Load() != 0 {
				t.Fatal("handler invoked on mcp attempt")
			}
			f.assertNothingStarted(t, c.name)
			if strings.Contains(f.logBuf.String(), testToken) {
				t.Fatal("token in log")
			}
		})
	}
}

func TestChannelLogsCategoryAndPeerOnly(t *testing.T) {
	f := newFixture(t, nil)
	f.serve()
	f.ident.set("nodeOTHER", []string{"tag:mcp-gateway"}, nil)
	f.get(f.httpClient(clientOpts{token: testToken}), "/manifest")
	l := f.logBuf.String()
	if !strings.Contains(l, "node_not_allowed") || !strings.Contains(l, "nodeOTHER") {
		t.Fatalf("expected category and node id in log: %s", l)
	}
}

func TestHTTPAuth(t *testing.T) {
	f := newFixture(t, nil)
	f.serve()
	cases := []struct {
		name   string
		opts   clientOpts
		path   string
		status int
	}{
		{"no token", clientOpts{}, "/manifest", 401},
		{"wrong token", clientOpts{token: testToken + "x"}, "/manifest", 401},
		{"short token", clientOpts{token: "a"}, "/manifest", 401},
		{"origin header", clientOpts{token: testToken, origin: "https://evil.example"}, "/manifest", 403},
		{"empty origin header", clientOpts{token: testToken, origin: emptyOrigin}, "/manifest", 403},
		{"other tailnet name", clientOpts{token: testToken, host: "mcp-node.evil.ts.net"}, "/manifest", 403},
		{"bare hostname", clientOpts{token: testToken, host: "mcp-node"}, "/manifest", 200},
		{"bare hostname :443", clientOpts{token: testToken, host: "mcp-node:443"}, "/manifest", 200},
		{"origin without token", clientOpts{origin: "https://evil.example"}, "/mcp/alpha", 403},
		{"foreign host", clientOpts{token: testToken, host: "evil.example"}, "/manifest", 403},
		{"lookalike host", clientOpts{token: testToken, host: "mcp-node-evil.tail-test.ts.net"}, "/manifest", 403},
		{"other port", clientOpts{token: testToken, host: "mcp-node.tail-test.ts.net:8443"}, "/manifest", 403},
		{"trailing dot", clientOpts{token: testToken, host: "mcp-node.tail-test.ts.net."}, "/manifest", 403},
		{"unknown server", clientOpts{token: testToken}, "/mcp/nope", 404},
		{"no token mcp", clientOpts{}, "/mcp/alpha", 401},
		{"unknown path", clientOpts{token: testToken}, "/other", 404},
		{"ok", clientOpts{token: testToken}, "/manifest", 200},
		{"healthz without token", clientOpts{}, "/healthz", 401},
		{"healthz wrong token", clientOpts{token: "x"}, "/healthz", 401},
		{"healthz ok", clientOpts{token: testToken}, "/healthz", 200},
	}
	for _, c := range cases {
		code, body, err := f.get(f.httpClient(c.opts), c.path)
		if err != nil || code != c.status {
			t.Fatalf("%s: code=%d err=%v", c.name, code, err)
		}
		if c.name == "healthz ok" && body != "ok" {
			t.Fatalf("healthz body %q", body)
		}
		if code >= 400 && strings.Contains(body, "alpha") {
			t.Fatalf("%s: error body leaks detail", c.name)
		}
	}
	f.assertNothingStarted(t, "http auth")
}

func TestServerPinnedByClient(t *testing.T) {
	f := newFixture(t, nil)
	f.serve()
	_, _, err := f.get(f.httpClient(clientOpts{token: testToken, nodePin: strings.Repeat("0", 64)}), "/manifest")
	if err == nil {
		t.Fatal("client accepted wrong server pin")
	}
}

func TestPinRotation(t *testing.T) {
	f := newFixture(t, nil)
	oldKey := f.gwKey
	f.serve()
	if code, _, err := f.get(f.httpClient(clientOpts{token: testToken, key: oldKey}), "/manifest"); err != nil || code != 200 {
		t.Fatalf("old key before rotation: %d %v", code, err)
	}
	newKey := genKey(t)
	// Overlap: both pins accepted.
	f.stop()
	f.cfg.GatewaySPKI = []string{pinOf(t, oldKey), pinOf(t, newKey)}
	f.hits.Store(0)
	f.serve()
	for _, k := range []*ecdsa.PrivateKey{oldKey, newKey} {
		if code, _, err := f.get(f.httpClient(clientOpts{token: testToken, key: k}), "/manifest"); err != nil || code != 200 {
			t.Fatalf("overlap: %d %v", code, err)
		}
	}
	// Old pin removed, listener restarted: old key rejected before any HTTP.
	f.stop()
	f.cfg.GatewaySPKI = []string{pinOf(t, newKey)}
	f.hits.Store(0)
	f.serve()
	if _, _, err := f.get(f.httpClient(clientOpts{token: testToken, key: oldKey}), "/manifest"); err == nil {
		t.Fatal("old key accepted after rotation")
	}
	if f.hits.Load() != 0 {
		t.Fatal("handler reached by old key")
	}
	if code, _, err := f.get(f.httpClient(clientOpts{token: testToken, key: newKey}), "/manifest"); err != nil || code != 200 {
		t.Fatalf("new key: %d %v", code, err)
	}
}

func TestNoResumptionWithRevokedPin(t *testing.T) {
	// Tickets are disabled, so a client cannot resume a session after its pin
	// is gone; and VerifyConnection runs on every handshake.
	f := newFixture(t, nil)
	f.serve()
	if f.node.tlsCfg.VerifyConnection == nil || !f.node.tlsCfg.SessionTicketsDisabled || f.node.tlsCfg.VerifyPeerCertificate != nil {
		t.Fatal("tls config must use VerifyConnection and disable tickets")
	}
	if f.node.tlsCfg.MinVersion != 0x0304 {
		t.Fatal("TLS 1.3 required")
	}
}

var _ = http.StatusOK
