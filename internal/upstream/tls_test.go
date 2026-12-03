package upstream

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp-gateway/internal/config"
)

type testKey struct {
	cert tls.Certificate
	spki string
	pem  []byte
	key  *ecdsa.PrivateKey
}

func newTestKey(t *testing.T, cn string) testKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	p8, _ := x509.MarshalPKCS8PrivateKey(k)
	return testKey{cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, spki: SPKIHash(leaf), key: k,
		pem: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: p8})}
}

type nodeFixture struct {
	web      *httptest.Server
	hits     atomic.Int32
	resumed  atomic.Int32
	auth     atomic.Value
	serverID atomic.Pointer[testKey]
}

// newNode serves MCP over TLS with a swappable self-signed key under an unrelated
// name. clientSPKI, when set, requires that exact client key.
func newNode(t *testing.T, clientSPKI string, maxVersion uint16, key testKey) *nodeFixture {
	t.Helper()
	f := &nodeFixture{}
	f.serverID.Store(&key)
	srv := mcp.NewServer(&mcp.Implementation{Name: "node-fixture", Version: "1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "echo", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest, map[string]any) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{}, nil, nil
	})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true})
	f.web = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.auth.Store(r.Header.Get("Authorization"))
		if r.TLS.DidResume {
			f.resumed.Add(1)
		}
		h.ServeHTTP(w, r)
	}))
	cfg := &tls.Config{MaxVersion: maxVersion, Certificates: []tls.Certificate{key.cert},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &f.serverID.Load().cert, nil }}
	if clientSPKI != "" {
		cfg.ClientAuth = tls.RequireAnyClientCert
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || SPKIHash(cs.PeerCertificates[0]) != clientSPKI {
				return ErrUpstream
			}
			return nil
		}
	}
	f.web.TLS = cfg
	f.web.StartTLS()
	t.Cleanup(f.web.Close)
	return f
}

func useRoute(t *testing.T, f *nodeFixture) {
	t.Helper()
	all := config.InternalRoutes{{Name: "node", Addr: netip.MustParseAddrPort(strings.TrimPrefix(f.web.URL, "https://"))}}
	prev := internalRoutes.Load()
	internalRoutes.Store(&all)
	t.Cleanup(func() { internalRoutes.Store(prev) })
}

func useClientKey(t *testing.T, k testKey) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "client.key")
	if err := os.WriteFile(path, k.pem, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ConfigureClientKeyFile(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { clientID = nil })
}

func nodeServer(pin string) config.Server {
	return config.Server{URL: "https://node.example.test/mcp", InternalRoute: "node", TLSServerSPKISHA256: pin, TLSClientAuth: true}
}

func fetch(s config.Server) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := FetchTools(ctx, s, "synthetic-upstream-token")
	return err
}

func TestPinnedMutualTLS(t *testing.T) {
	srvKey, gwKey := newTestKey(t, "unrelated.test"), newTestKey(t, "gw")
	useClientKey(t, gwKey)
	if got, ok := ClientSPKI(); !ok || got == "" {
		t.Fatal("client spki unavailable")
	}
	f := newNode(t, mustClientSPKI(t), tls.VersionTLS13, srvKey)
	useRoute(t, f)
	if err := fetch(nodeServer(srvKey.spki)); err != nil {
		t.Fatal(err)
	}
	if f.hits.Load() == 0 || f.auth.Load().(string) != "Bearer synthetic-upstream-token" {
		t.Fatal("pinned request not served")
	}
	// Read-once connections use the same TLS rules.
	_, closeFn, err := ConnectReadOnceWithToken(context.Background(), nodeServer(srvKey.spki), "synthetic-upstream-token")
	if err != nil {
		t.Fatal(err)
	}
	closeFn()
}

func mustClientSPKI(t *testing.T) string {
	s, ok := ClientSPKI()
	if !ok {
		t.Fatal("no client key")
	}
	return s
}

func TestWrongPinSendsNoRequest(t *testing.T) {
	srvKey, gwKey, other := newTestKey(t, "n"), newTestKey(t, "gw"), newTestKey(t, "o")
	useClientKey(t, gwKey)
	f := newNode(t, mustClientSPKI(t), tls.VersionTLS13, srvKey)
	useRoute(t, f)
	if fetch(nodeServer(other.spki)) == nil {
		t.Fatal("wrong pin accepted")
	}
	if f.hits.Load() != 0 || f.auth.Load() != nil {
		t.Fatal("request or credential reached an unpinned server")
	}
}

func TestCAValidCertWithWrongPinFails(t *testing.T) {
	gwKey, other := newTestKey(t, "gw"), newTestKey(t, "o")
	useClientKey(t, gwKey)
	web := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("request reached server") }))
	web.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	web.StartTLS()
	defer web.Close()
	all := config.InternalRoutes{{Name: "node", Addr: netip.MustParseAddrPort(strings.TrimPrefix(web.URL, "https://"))}}
	prev, prevRoots := internalRoutes.Load(), testRootCAs
	internalRoutes.Store(&all)
	testRootCAs = web.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	defer func() { internalRoutes.Store(prev); testRootCAs = prevRoots }()
	s := nodeServer(other.spki)
	s.URL = "https://example.com/mcp" // name valid for the httptest CA certificate
	if fetch(s) == nil {
		t.Fatal("CA-valid certificate with wrong pin accepted")
	}
}

func TestTLS12ServerRejectedWhenPinned(t *testing.T) {
	srvKey, gwKey := newTestKey(t, "n"), newTestKey(t, "gw")
	useClientKey(t, gwKey)
	f := newNode(t, mustClientSPKI(t), tls.VersionTLS12, srvKey)
	useRoute(t, f)
	if fetch(nodeServer(srvKey.spki)) == nil || f.hits.Load() != 0 {
		t.Fatal("TLS 1.2 accepted")
	}
}

func TestClientAuthFailures(t *testing.T) {
	srvKey, gwKey, wrong := newTestKey(t, "n"), newTestKey(t, "gw"), newTestKey(t, "w")
	f := newNode(t, gwKey.spki, tls.VersionTLS13, srvKey)
	useRoute(t, f)
	// No client key configured: fail closed before dialing.
	clientID = nil
	if err := fetch(nodeServer(srvKey.spki)); err == nil || f.hits.Load() != 0 {
		t.Fatal("missing client key accepted", err)
	}
	if _, _, err := ConnectWithToken(context.Background(), nodeServer(srvKey.spki), "t"); err != ErrClientAuthUnavailable {
		t.Fatal(err)
	}
	// Wrong client key is rejected by the server.
	useClientKey(t, wrong)
	if fetch(nodeServer(srvKey.spki)) == nil || f.hits.Load() != 0 {
		t.Fatal("wrong client key accepted")
	}
	// Expected client key passes.
	useClientKey(t, gwKey)
	if err := fetch(nodeServer(srvKey.spki)); err != nil {
		t.Fatal(err)
	}
}

func TestPartialNodeModeFailsClosed(t *testing.T) {
	srvKey, gwKey := newTestKey(t, "n"), newTestKey(t, "gw")
	useClientKey(t, gwKey)
	f := newNode(t, mustClientSPKI(t), tls.VersionTLS13, srvKey)
	useRoute(t, f)
	for _, s := range []config.Server{
		{URL: "https://node.example.test/mcp", TLSServerSPKISHA256: srvKey.spki, TLSClientAuth: true},
		{URL: "https://node.example.test/mcp", InternalRoute: "node", TLSServerSPKISHA256: srvKey.spki},
		{URL: "https://node.example.test/mcp", InternalRoute: "node", TLSClientAuth: true},
		{URL: "https://node.example.test/mcp", InternalRoute: "undefined", TLSServerSPKISHA256: srvKey.spki, TLSClientAuth: true},
	} {
		if fetch(s) == nil {
			t.Fatalf("accepted %+v", s)
		}
	}
	if f.hits.Load() != 0 {
		t.Fatal("request sent")
	}
}

func TestRotationRejectsOldKeyWithFullHandshake(t *testing.T) {
	a, b, gwKey := newTestKey(t, "a"), newTestKey(t, "b"), newTestKey(t, "gw")
	useClientKey(t, gwKey)
	f := newNode(t, mustClientSPKI(t), tls.VersionTLS13, a)
	f.web.TLS.SessionTicketsDisabled = false
	useRoute(t, f)
	for i := 0; i < 2; i++ {
		if err := fetch(nodeServer(a.spki)); err != nil {
			t.Fatal(err)
		}
	}
	before := f.hits.Load()
	f.serverID.Store(&b) // server rotates its key; the gateway still pins the old one
	if fetch(nodeServer(a.spki)) == nil || f.hits.Load() != before {
		t.Fatal("old pin accepted after server key rotation")
	}
	if err := fetch(nodeServer(b.spki)); err != nil {
		t.Fatal(err)
	}
	if f.resumed.Load() != 0 {
		t.Fatal("a session was resumed; every connection must verify fully")
	}
}

func TestClientKeyFileValidation(t *testing.T) {
	k := newTestKey(t, "gw")
	dir := t.TempDir()
	write := func(name string, data []byte, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Cleanup(func() { clientID = nil })
	if err := ConfigureClientKeyFile(write("ok", k.pem, 0o600)); err != nil {
		t.Fatal(err)
	}
	if err := ConfigureClientKeyFile(write("wide", k.pem, 0o644)); err == nil {
		t.Fatal("0644 accepted")
	}
	secret := []byte("-----BEGIN " + "PRIVATE KEY-----\nc3VwZXItc2VjcmV0LWdhcmJhZ2U=\n-----END " + "PRIVATE KEY-----\n")
	err := ConfigureClientKeyFile(write("garbage", secret, 0o600))
	if err == nil || strings.Contains(err.Error(), "c3VwZXI") || strings.Contains(err.Error(), "garbage") {
		t.Fatal("garbage accepted or leaked", err)
	}
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	der, _ := x509.MarshalPKCS8PrivateKey(p384)
	if ConfigureClientKeyFile(write("p384", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)) == nil {
		t.Fatal("P-384 accepted")
	}
	_, ed, _ := ed25519.GenerateKey(rand.Reader)
	der, _ = x509.MarshalPKCS8PrivateKey(ed)
	if err := ConfigureClientKeyFile(write("ed", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)); err != nil {
		t.Fatal(err)
	}
	if ConfigureClientKeyFile(filepath.Join(dir, "missing")) == nil {
		t.Fatal("missing accepted")
	}
	if err := ConfigureClientKeyFile(""); err != nil {
		t.Fatal(err)
	}
	if _, ok := ClientSPKI(); ok {
		t.Fatal("feature should be off")
	}
}

func TestClientKeyFileRejectsSymlinkAndOtherOwner(t *testing.T) {
	k := newTestKey(t, "gw")
	dir := t.TempDir()
	real := filepath.Join(dir, "real.key")
	if err := os.WriteFile(real, k.pem, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.key")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symlinks unavailable: ", err)
	}
	t.Cleanup(func() { clientID = nil })
	if err := ConfigureClientKeyFile(link); err != ErrClientKey {
		t.Fatal("symlink accepted", err)
	}
	if err := ConfigureClientKeyFile(dir); err != ErrClientKey {
		t.Fatal("directory accepted", err)
	}
	if os.Getuid() == 0 {
		t.Skip("owner mismatch cannot be produced as root; symlink and mode checks ran")
	}
	// A file owned by another uid cannot be created without privileges, so the
	// owner rule is covered only by ownedByUs on our own file here.
	info, _ := os.Lstat(real)
	if !ownedByUs(info) {
		t.Fatal("own file reported as foreign")
	}
}
