package node

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const secretEnvValue = "SYNTHETIC-ENV-SECRET-VALUE-9f3a"

// sockDir returns a short private directory (Unix socket paths are limited).
func sockDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "ms")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func statusFixture(t *testing.T, opts StatusOptions) (*fixture, *StatusServer, string) {
	t.Helper()
	sock := filepath.Join(sockDir(t), "s.sock")
	f := newFixture(t, func(c *Config) {
		c.StatusSocket = sock
		sc := c.Servers["alpha"]
		sc.Env["SECRET_ENV"] = secretEnvValue
		c.Servers["alpha"] = sc
	})
	f.serve()
	ss, err := StartStatusServer(f.cfg, f.sup, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ss.Close)
	return f, ss, sock
}

func unixClient(sock string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}, DisableKeepAlives: true}}
}

func getStatus(t *testing.T, sock string) (StatusDoc, string) {
	t.Helper()
	resp, err := unixClient(sock).Get("http://status/status")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var d StatusDoc
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	return d, string(b)
}

func TestStatusSocketModeAndDocument(t *testing.T) {
	f, ss, sock := statusFixture(t, StatusOptions{}) // default peer credential check
	fi, err := os.Lstat(sock)
	if err != nil || fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode: %v %v", fi, err)
	}
	ss.SetTailnet(true, "mcp-node.tail-test.ts.net")
	d, _ := getStatus(t, sock)
	if d.Version != 1 || d.NodeName != "testnode" || !d.Tailnet.Up || d.Tailnet.FQDN != "mcp-node.tail-test.ts.net" {
		t.Fatalf("doc: %+v", d)
	}
	if len(d.Servers) != 3 || d.Servers[0].Name != "alpha" || d.Servers[0].Tools != 6 || d.Servers[0].Running {
		t.Fatalf("servers: %+v", d.Servers)
	}
	if d.Servers[0].LastUsed != nil || d.Servers[0].LastCrash != nil || d.RecentCalls == nil || d.Events == nil {
		t.Fatalf("null/empty handling: %+v", d)
	}
	_ = f
}

func TestStatusReflectsCallsWithoutSecrets(t *testing.T) {
	f, _, sock := statusFixture(t, StatusOptions{})
	cs, err := f.mcpSession("alpha", clientOpts{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]any{"text": "ARG-SECRET-PAYLOAD"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "secret"}); err == nil {
		t.Fatal("denied tool allowed")
	}
	d, raw := getStatus(t, sock)
	a := d.Servers[0]
	if !a.Running || a.CallsTotal != 2 || a.ErrorsTotal != 1 || a.LastUsed == nil {
		t.Fatalf("alpha: %+v", a)
	}
	if len(d.RecentCalls) != 2 || d.RecentCalls[0].Tool != "secret" || d.RecentCalls[0].Status != "denied" || d.RecentCalls[1].Status != "ok" {
		t.Fatalf("calls: %+v", d.RecentCalls)
	}
	if len(d.Events) == 0 || d.Events[0].Kind != "child_started" || d.Events[0].Server != "alpha" {
		t.Fatalf("events: %+v", d.Events)
	}
	for _, secret := range []string{secretEnvValue, testToken, "ARG-SECRET-PAYLOAD", f.nodePin, pinOf(t, f.gwKey), f.cfg.TokenFile, f.cfg.TLSKeyFile, "echo:"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("status output leaks %q", secret)
		}
	}
}

func TestStatusPeerRejectionRecorded(t *testing.T) {
	f, _, sock := statusFixture(t, StatusOptions{})
	lg := slog.New(f.sup.Recorder().WrapHandler(f.node0Logger().Handler()))
	lg.Warn("peer rejected", "category", "node_not_allowed", "peer_node_id", "nodeGATEWAY")
	lg.Info("call", "category", "ignored")
	d, raw := getStatus(t, sock)
	if len(d.Events) != 1 || d.Events[0].Kind != "peer_rejected" || d.Events[0].Category != "node_not_allowed" {
		t.Fatalf("events: %+v", d.Events)
	}
	if strings.Contains(raw, "nodeGATEWAY") {
		t.Fatal("peer node id leaked")
	}
}

func TestStatusForeignUIDClosedWithoutResponse(t *testing.T) {
	_, _, sock := statusFixture(t, StatusOptions{PeerUID: func(net.Conn) (int, error) { return os.Getuid() + 1, nil }})
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = c.Write([]byte("GET /status HTTP/1.1\r\nHost: x\r\n\r\n"))
	b, _ := io.ReadAll(c)
	if len(b) != 0 {
		t.Fatalf("got %d bytes", len(b))
	}
	// A failing credential lookup is also refused.
	_, _, sock2 := statusFixture(t, StatusOptions{PeerUID: func(net.Conn) (int, error) { return 0, io.ErrUnexpectedEOF }})
	c2, err := net.Dial("unix", sock2)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	c2.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = c2.Write([]byte("GET /status HTTP/1.1\r\nHost: x\r\n\r\n"))
	if b, _ := io.ReadAll(c2); len(b) != 0 {
		t.Fatal("answered after credential error")
	}
}

func TestStatusRoutes(t *testing.T) {
	_, _, sock := statusFixture(t, StatusOptions{})
	c := unixClient(sock)
	for _, tc := range []struct {
		method, path, origin string
		want                 int
	}{
		{"POST", "/status", "", 405}, {"GET", "/", "", 404}, {"GET", "/status/x", "", 404},
		{"GET", "/healthz", "", 404}, {"GET", "/status", "http://evil", 403}, {"GET", "/status", "", 200},
	} {
		req, _ := http.NewRequest(tc.method, "http://status"+tc.path, nil)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s %s origin=%q: %d want %d", tc.method, tc.path, tc.origin, resp.StatusCode, tc.want)
		}
	}
}

func TestStatusSocketPathChecks(t *testing.T) {
	f := newFixture(t, nil)
	f.serve()
	start := func(path string) error {
		cfg := *f.cfg
		cfg.StatusSocket = path
		ss, err := StartStatusServer(&cfg, f.sup, StatusOptions{})
		if err == nil {
			ss.Close()
		}
		return err
	}
	// Parent not 0700.
	open := sockDir(t)
	os.Chmod(open, 0o755)
	if err := start(filepath.Join(open, "s")); err == nil {
		t.Fatal("0755 parent accepted")
	}
	// Stale regular file.
	dir := sockDir(t)
	reg := filepath.Join(dir, "s")
	os.WriteFile(reg, []byte("x"), 0o600)
	if err := start(reg); err == nil {
		t.Fatal("regular file replaced")
	}
	if b, _ := os.ReadFile(reg); string(b) != "x" {
		t.Fatal("regular file modified")
	}
	// Stale socket of the current user is replaced.
	stale := filepath.Join(dir, "t")
	ul, err := net.ListenUnix("unix", &net.UnixAddr{Name: stale, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ul.SetUnlinkOnClose(false)
	ul.Close()
	if err := start(stale); err != nil {
		t.Fatalf("stale socket: %v", err)
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Fatal("socket file left after close")
	}
	// A live socket is not taken over.
	live := filepath.Join(dir, "u")
	ll, err := net.Listen("unix", live)
	if err != nil {
		t.Fatal(err)
	}
	defer ll.Close()
	if err := start(live); err == nil {
		t.Fatal("live socket replaced")
	}
}

func TestConfigStatusSocketValidation(t *testing.T) {
	for _, tc := range []struct {
		name string
		mod  func(*Config)
		ok   bool
	}{
		{"off", func(c *Config) {}, true},
		{"relative", func(c *Config) { c.StatusSocket = "s.sock" }, false},
		{"unclean", func(c *Config) { c.StatusSocket = filepath.Join(c.TSNetStateDir, "..", "s") }, false},
		{"parent ok", func(c *Config) { c.StatusSocket = filepath.Join(sockDir(t), "s") }, true},
		{"too long", func(c *Config) { c.StatusSocket = "/" + strings.Repeat("a", 120) }, false},
		{"missing parent", func(c *Config) { c.StatusSocket = filepath.Join(c.TSNetStateDir, "nope", "s") }, false},
		{"open parent", func(c *Config) {
			d := t.TempDir()
			os.Chmod(d, 0o755)
			c.StatusSocket = filepath.Join(d, "s")
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			os.Chmod(dir, 0o700)
			f := newFixture(t, nil)
			cfg := *f.cfg
			cfg.Servers = map[string]ServerConfig{}
			for k, v := range f.cfg.Servers {
				cfg.Servers[k] = v
			}
			tc.mod(&cfg)
			err := cfg.Validate()
			if (err == nil) != tc.ok {
				t.Fatalf("ok=%v err=%v", tc.ok, err)
			}
		})
	}
}

func TestRecorderBounds(t *testing.T) {
	r := newRecorder()
	for i := 0; i < 350; i++ {
		r.call("s", "t", "ok", time.Millisecond)
		r.event("child_started", "s", "")
	}
	calls, events := r.Recent()
	if len(calls) != maxRecentCalls || len(events) != maxEvents {
		t.Fatalf("len %d %d", len(calls), len(events))
	}
	if c, _ := r.total("s"); c != 350 {
		t.Fatalf("total %d", c)
	}
}

func TestStatusCloseRemovesSocket(t *testing.T) {
	_, ss, sock := statusFixture(t, StatusOptions{})
	ss.Close()
	ss.Close()
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatal("socket file remains")
	}
}
