package upstream

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mcp-gateway/internal/config"
)

const manifestHost = "node.example.test"
const manifestToken = "synthetic-node-token-0123"

type manifestNode struct {
	web  *httptest.Server
	hits atomic.Int32
	auth atomic.Value
	path atomic.Value
}

func newManifestNode(t *testing.T, key testKey, gwSPKI string, handler http.HandlerFunc) *manifestNode {
	t.Helper()
	n := &manifestNode{}
	n.web = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.hits.Add(1)
		n.auth.Store(r.Header.Get("Authorization"))
		n.path.Store(r.URL.Path)
		handler(w, r)
	}))
	n.web.TLS = &tls.Config{MaxVersion: tls.VersionTLS13, Certificates: []tls.Certificate{key.cert}, ClientAuth: tls.RequireAnyClientCert,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || SPKIHash(cs.PeerCertificates[0]) != gwSPKI {
				return ErrUpstream
			}
			return nil
		}}
	n.web.StartTLS()
	t.Cleanup(n.web.Close)
	all := config.InternalRoutes{{Name: "node", Addr: netip.MustParseAddrPort(strings.TrimPrefix(n.web.URL, "https://"))}}
	prev := internalRoutes.Load()
	internalRoutes.Store(&all)
	t.Cleanup(func() { internalRoutes.Store(prev) })
	return n
}

func fetchManifest(pin, token string) (NodeManifest, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return FetchNodeManifest(ctx, manifestHost, "node", pin, token)
}

func serveBody(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}
}

const goodManifest = `{"node":"mac","version":1,"servers":[{"name":"filesystem","description":"Files","tools":["read_file","list_dir"],"config_hash":"abc"}]}`

func TestFetchNodeManifestPinnedMutualTLS(t *testing.T) {
	srvKey, gwKey := newTestKey(t, "n"), newTestKey(t, "gw")
	useClientKey(t, gwKey)
	n := newManifestNode(t, srvKey, mustClientSPKI(t), serveBody(goodManifest))
	m, err := fetchManifest(srvKey.spki, manifestToken)
	if err != nil {
		t.Fatal(err)
	}
	if m.Node != "mac" || len(m.Servers) != 1 || m.Servers[0].Name != "filesystem" || len(m.Servers[0].Tools) != 2 {
		t.Fatalf("%+v", m)
	}
	if n.auth.Load().(string) != "Bearer "+manifestToken || n.path.Load().(string) != "/manifest" {
		t.Fatal("request not authenticated or wrong path")
	}
}

func TestFetchNodeManifestWrongPinSendsNoRequest(t *testing.T) {
	srvKey, gwKey, other := newTestKey(t, "n"), newTestKey(t, "gw"), newTestKey(t, "o")
	useClientKey(t, gwKey)
	n := newManifestNode(t, srvKey, mustClientSPKI(t), serveBody(goodManifest))
	_, err := fetchManifest(other.spki, manifestToken)
	if err == nil {
		t.Fatal("wrong pin accepted")
	}
	if n.hits.Load() != 0 || n.auth.Load() != nil {
		t.Fatal("request or credential reached an unpinned server")
	}
	if strings.Contains(err.Error(), manifestToken) {
		t.Fatal("token in error")
	}
}

func TestFetchNodeManifestNoClientKeyFailsBeforeDial(t *testing.T) {
	srvKey, gwKey := newTestKey(t, "n"), newTestKey(t, "gw")
	useClientKey(t, gwKey)
	n := newManifestNode(t, srvKey, mustClientSPKI(t), serveBody(goodManifest))
	clientID = nil
	_, err := fetchManifest(srvKey.spki, manifestToken)
	if !errors.Is(err, ErrClientAuthUnavailable) || n.hits.Load() != 0 {
		t.Fatal(err, n.hits.Load())
	}
}

func TestFetchNodeManifestRejectsRedirectAndStatuses(t *testing.T) {
	srvKey, gwKey := newTestKey(t, "n"), newTestKey(t, "gw")
	useClientKey(t, gwKey)
	cases := map[string]struct {
		h    http.HandlerFunc
		want error
	}{
		"redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://other.example.test/manifest", 302)
		}, ErrManifestUnavailable},
		"401": {func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }, ErrManifestUnauthorized},
		"403": {func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }, ErrManifestForbidden},
		"500": {func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }, ErrManifestUnavailable},
	}
	for name, c := range cases {
		n := newManifestNode(t, srvKey, mustClientSPKI(t), c.h)
		if _, err := fetchManifest(srvKey.spki, manifestToken); !errors.Is(err, c.want) {
			t.Fatal(name, err)
		}
		if n.hits.Load() != 1 {
			t.Fatal(name, "retried or followed redirect", n.hits.Load())
		}
	}
}

func TestFetchNodeManifestStrictDecoding(t *testing.T) {
	srvKey, gwKey := newTestKey(t, "n"), newTestKey(t, "gw")
	useClientKey(t, gwKey)
	tools := make([]string, 257)
	for i := range tools {
		tools[i] = `"t"`
	}
	manyServers := make([]string, 65)
	for i := range manyServers {
		manyServers[i] = `{"name":"s` + strings.Repeat("a", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + `","description":"","tools":[],"config_hash":""}`
	}
	bad := map[string]string{
		"unknown field":   `{"node":"mac","version":1,"servers":[],"extra":1}`,
		"unknown server":  `{"node":"mac","version":1,"servers":[{"name":"a","description":"","tools":[],"config_hash":"","x":1}]}`,
		"version":         `{"node":"mac","version":2,"servers":[]}`,
		"node name":       `{"node":"-mac","version":1,"servers":[]}`,
		"server name":     `{"node":"mac","version":1,"servers":[{"name":"a/b","description":"","tools":[],"config_hash":""}]}`,
		"duplicate name":  `{"node":"mac","version":1,"servers":[{"name":"a","description":"","tools":[],"config_hash":""},{"name":"a","description":"","tools":[],"config_hash":""}]}`,
		"too many tools":  `{"node":"mac","version":1,"servers":[{"name":"a","description":"","tools":[` + strings.Join(tools, ",") + `],"config_hash":""}]}`,
		"too many server": `{"node":"mac","version":1,"servers":[` + strings.Join(manyServers, ",") + `]}`,
		"trailing data":   goodManifest + `{}`,
		"oversize":        `{"node":"mac","version":1,"servers":[{"name":"a","description":"` + strings.Repeat("x", 300<<10) + `","tools":[],"config_hash":""}]}`,
		"not json":        `<html>`,
	}
	for name, body := range bad {
		n := newManifestNode(t, srvKey, mustClientSPKI(t), serveBody(body))
		if _, err := fetchManifest(srvKey.spki, manifestToken); !errors.Is(err, ErrManifestInvalid) {
			t.Fatal(name, err)
		}
		_ = n
	}
}

func TestFetchNodeManifestRejectsBadInputsWithoutLeakingToken(t *testing.T) {
	srvKey, gwKey := newTestKey(t, "n"), newTestKey(t, "gw")
	useClientKey(t, gwKey)
	n := newManifestNode(t, srvKey, mustClientSPKI(t), serveBody(goodManifest))
	ctx := context.Background()
	for _, tc := range [][4]string{{"10.0.0.1", "node", srvKey.spki, manifestToken}, {"a.b/x", "node", srvKey.spki, manifestToken}, {manifestHost, "node", "ABC", manifestToken}, {manifestHost, "node", srvKey.spki, "short"}, {manifestHost, "missing", srvKey.spki, manifestToken}} {
		_, err := FetchNodeManifest(ctx, tc[0], tc[1], tc[2], tc[3])
		if err == nil || strings.Contains(err.Error(), manifestToken) {
			t.Fatal(tc, err)
		}
	}
	if n.hits.Load() != 0 {
		t.Fatal("request sent for invalid input")
	}
}

func TestValidNodeHost(t *testing.T) {
	for _, ok := range []string{"mac.tailnet.ts.net", "node.example.test", "mac"} {
		if !ValidNodeHost(ok) {
			t.Fatal(ok)
		}
	}
	for _, bad := range []string{"", "1.2.3.4", "::1", "[::1]", "Mac.Example", "a.b.", "https://a.b", "a.b/c", "a.b:443", "a_b.c", "-a.b", "u@a.b", "a.b.1"} {
		if ValidNodeHost(bad) {
			t.Fatal(bad)
		}
	}
}
