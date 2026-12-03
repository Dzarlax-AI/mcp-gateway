package node

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMain(m *testing.M) {
	if os.Getenv("NODE_TEST_CHILD") != "" {
		runChild()
		return
	}
	os.Exit(m.Run())
}

const testToken = "0123456789abcdef0123456789abcdef-synthetic"

type fakeIdent struct {
	mu   sync.Mutex
	id   string
	tags []string
	err  error
}

func (f *fakeIdent) set(id string, tags []string, err error) {
	f.mu.Lock()
	f.id, f.tags, f.err = id, tags, err
	f.mu.Unlock()
}

func (f *fakeIdent) WhoIs(ctx context.Context, remote string) (string, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.id, f.tags, f.err
}

type fixture struct {
	t              *testing.T
	dir            string
	cfg            *Config
	sup            *Supervisor
	node           *Node
	ident          *fakeIdent
	gwKey          *ecdsa.PrivateKey
	nodePin        string
	starts         map[string]*atomic.Int32
	hits           atomic.Int32
	addr           string
	httpSrv        *http.Server
	logBuf         *lockedBuf
	backoff        time.Duration
	queueWait      time.Duration
	cancelGrace    time.Duration
	cancelGraceSet bool
	serverFn       func(string, ServerConfig) ServerConfig
}

type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func genKey(t *testing.T) *ecdsa.PrivateKey {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func pinOf(t *testing.T, k *ecdsa.PrivateKey) string {
	h, err := SPKIHash(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// newFixture creates a node config over the synthetic child with the given
// server tool allowlists, but does not start serving.
func newFixture(t *testing.T, mod func(*Config)) *fixture {
	t.Helper()
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	state := filepath.Join(dir, "state")
	must(os.Mkdir(state, 0o700))
	nodeKeyPath := filepath.Join(dir, "node.key")
	pin, err := GenerateKeyFile(nodeKeyPath)
	must(err)
	writeFile(t, filepath.Join(dir, "token"), testToken+"\n", 0o600)
	exe, err := os.Executable()
	must(err)
	gw := genKey(t)
	mkServer := func(name string, tools []string, conc int) ServerConfig {
		return ServerConfig{
			Description: "synthetic " + name, Command: exe,
			Env:   map[string]string{"NODE_TEST_CHILD": name, "NODE_TEST_DIR": dir},
			Tools: tools, CallTimeout: Duration(10 * time.Second), MaxConcurrency: conc,
		}
	}
	cfg := &Config{
		NodeName: "testnode", TailnetHostname: "mcp-node", TSNetStateDir: state,
		AllowedPeerTags: []string{"tag:mcp-gateway"}, AllowedPeerNodes: []string{"nodeGATEWAY"},
		TLSKeyFile: nodeKeyPath, GatewaySPKI: []string{pinOf(t, gw)}, TokenFile: filepath.Join(dir, "token"),
		IdleTimeout: Duration(time.Minute), MaxProcesses: 8,
		Servers: map[string]ServerConfig{
			"alpha": mkServer("alpha", []string{"echo", "fail", "slow", "sleep", "crash", "envkeys"}, 2),
			"beta":  mkServer("beta", []string{"echo"}, 1),
			"gamma": mkServer("gamma", []string{}, 1),
		},
	}
	if mod != nil {
		mod(cfg)
	}
	must(cfg.Validate())
	f := &fixture{t: t, dir: dir, cfg: cfg, gwKey: gw, nodePin: pin, ident: &fakeIdent{id: "nodeGATEWAY", tags: []string{"tag:mcp-gateway"}},
		starts: map[string]*atomic.Int32{}, logBuf: &lockedBuf{}}
	for n := range cfg.Servers {
		f.starts[n] = &atomic.Int32{}
	}
	return f
}

// serve (re)starts supervisor, node and listener from f.cfg.
func (f *fixture) serve() {
	f.t.Helper()
	logger := slog.New(slog.NewTextHandler(f.logBuf, nil))
	sup, err := NewSupervisor(f.cfg, logger)
	if err != nil {
		f.t.Fatal(err)
	}
	sup.Backoff = f.backoff
	if f.cancelGraceSet {
		sup.CancelGrace = f.cancelGrace
	}
	if f.queueWait > 0 {
		sup.QueueWait = f.queueWait
	}
	sup.OnStart = func(n string) { f.starts[n].Add(1) }
	nd, err := New(f.cfg, sup, f.ident, logger)
	if err != nil {
		f.t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		f.t.Fatal(err)
	}
	nd.SetFQDN(testHost)
	h := nd.Handler()
	srv := nd.HTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		h.ServeHTTP(w, r)
	}))
	tl := nd.Listener(ln)
	go srv.Serve(tl)
	f.sup, f.node, f.httpSrv, f.addr = sup, nd, srv, ln.Addr().String()
	f.t.Cleanup(f.stop)
}

func (f *fixture) stop() {
	if f.httpSrv != nil {
		f.httpSrv.Close()
		f.httpSrv = nil
		f.sup.Shutdown()
	}
}

type clientOpts struct {
	key     *ecdsa.PrivateKey
	noCert  bool
	maxTLS  uint16
	token   string
	origin  string
	nodePin string
	host    string // Host header; default testHost
}

const testHost = "mcp-node.tail-test.ts.net"

func (f *fixture) httpClient(o clientOpts) *http.Client {
	if o.key == nil {
		o.key = f.gwKey
	}
	pin := o.nodePin
	if pin == "" {
		pin = f.nodePin
	}
	cfg := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12, MaxVersion: o.maxTLS,
		VerifyConnection: func(cs tls.ConnectionState) error {
			h, err := SPKIHash(cs.PeerCertificates[0].PublicKey.(*ecdsa.PublicKey))
			if err != nil || h != pin {
				return errors.New("server pin mismatch")
			}
			return nil
		}}
	if !o.noCert {
		c, err := SelfSignedCert(o.key, "gateway", false)
		if err != nil {
			f.t.Fatal(err)
		}
		cfg.Certificates = []tls.Certificate{c}
	}
	tr := &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}
	f.t.Cleanup(tr.CloseIdleConnections)
	host := o.host
	if host == "" {
		host = testHost
	}
	return &http.Client{Transport: &hdrTransport{tr, o.token, o.origin, host}, Timeout: 20 * time.Second}
}

// emptyOrigin makes the client send an Origin header with an empty value.
const emptyOrigin = "<empty>"

type hdrTransport struct {
	rt     http.RoundTripper
	token  string
	origin string
	host   string
}

func (h *hdrTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Host = h.host
	if h.token != "" {
		r.Header.Set("Authorization", "Bearer "+h.token)
	}
	if h.origin == emptyOrigin {
		r.Header["Origin"] = []string{""}
	} else if h.origin != "" {
		r.Header.Set("Origin", h.origin)
	}
	return h.rt.RoundTrip(r)
}

func (f *fixture) get(c *http.Client, path string) (int, string, error) {
	resp, err := c.Get("https://" + f.addr + path)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

func (f *fixture) mcpSession(server string, o clientOpts) (*mcp.ClientSession, error) {
	if o.token == "" {
		o.token = testToken
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	tr := &mcp.StreamableClientTransport{Endpoint: "https://" + f.addr + "/mcp/" + server, HTTPClient: f.httpClient(o),
		MaxRetries: -1, DisableStandaloneSSE: true}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(ctx, tr, nil)
	if err == nil {
		f.t.Cleanup(func() { cs.Close() })
	}
	return cs, err
}

func (f *fixture) callsOf(server string) []string {
	b, err := os.ReadFile(filepath.Join(f.dir, "calls-"+server))
	if err != nil {
		return nil
	}
	return strings.Fields(string(b))
}

func pemKeyBytes(t *testing.T, k *ecdsa.PrivateKey) []byte {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
}

func (f *fixture) node0Logger() *slog.Logger { return slog.New(slog.NewTextHandler(f.logBuf, nil)) }
