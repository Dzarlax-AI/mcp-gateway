package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func textOf(r *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			b.WriteString(t.Text)
		}
	}
	return b.String()
}

func call(cs *mcp.ClientSession, ctx context.Context, tool string, args map[string]any) (*mcp.CallToolResult, error) {
	return cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
}

func TestListAndCallThreeServers(t *testing.T) {
	f := newFixture(t, nil)
	f.serve()
	ctx := context.Background()
	want := map[string][]string{"alpha": {"crash", "echo", "envkeys", "fail", "sleep", "slow"}, "beta": {"echo"}, "gamma": {}}
	for name, tools := range want {
		cs, err := f.mcpSession(name, clientOpts{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		lr, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatalf("%s list: %v", name, err)
		}
		got := map[string]bool{}
		for _, tl := range lr.Tools {
			got[tl.Name] = true
			if tl.InputSchema == nil || tl.Annotations == nil || !tl.Annotations.ReadOnlyHint {
				t.Fatalf("%s/%s: schema/annotations not preserved", name, tl.Name)
			}
		}
		if len(got) != len(tools) {
			t.Fatalf("%s: got %v want %v", name, got, tools)
		}
		for _, n := range tools {
			if !got[n] {
				t.Fatalf("%s missing %s", name, n)
			}
		}
		if got["secret"] {
			t.Fatal("secret tool visible")
		}
	}
	// call, structured content and isError preserved
	cs, _ := f.mcpSession("alpha", clientOpts{})
	r, err := call(cs, ctx, "echo", map[string]any{"text": "hi"})
	if err != nil || r.IsError || textOf(r) != "echo:hi" {
		t.Fatalf("echo: %v %+v", err, r)
	}
	sc, _ := json.Marshal(r.StructuredContent)
	if string(sc) != `{"echo":"hi"}` {
		t.Fatalf("structured content: %s", sc)
	}
	r, err = call(cs, ctx, "fail", nil)
	if err != nil || !r.IsError || textOf(r) != "synthetic failure" {
		t.Fatalf("fail: %v %+v", err, r)
	}
}

func TestDeniedToolNeverDispatched(t *testing.T) {
	f := newFixture(t, nil)
	f.serve()
	cs, err := f.mcpSession("beta", clientOpts{}) // initialize does not start a child
	if err != nil {
		t.Fatal(err)
	}
	if f.starts["beta"].Load() != 0 {
		t.Fatal("child started by initialize")
	}
	if _, err := call(cs, context.Background(), "secret", nil); err == nil {
		t.Fatal("denied tool succeeded")
	}
	// Also for a server whose allowlist is empty.
	cs2, _ := f.mcpSession("gamma", clientOpts{})
	if _, err := call(cs2, context.Background(), "echo", map[string]any{"text": "x"}); err == nil {
		t.Fatal("empty allowlist allowed a call")
	}
	if f.starts["beta"].Load() != 0 || f.starts["gamma"].Load() != 0 || len(f.callsOf("beta")) != 0 {
		t.Fatal("denied call started or reached a child")
	}
	// Allowed tool on beta runs, denied one still never reaches the child.
	if r, err := call(cs, context.Background(), "echo", map[string]any{"text": "ok"}); err != nil || textOf(r) != "echo:ok" {
		t.Fatalf("%v", err)
	}
	if _, err := call(cs, context.Background(), "secret", nil); err == nil {
		t.Fatal("denied tool succeeded")
	}
	for _, c := range f.callsOf("beta") {
		if c == "secret" {
			t.Fatal("secret dispatched")
		}
	}
}

func TestManifestStartsNothing(t *testing.T) {
	f := newFixture(t, nil)
	f.serve()
	code, body, err := f.get(f.httpClient(clientOpts{token: testToken}), "/manifest")
	if err != nil || code != 200 {
		t.Fatal(code, err)
	}
	var m manifestDoc
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	if m.Node != "testnode" || m.Version != 1 || len(m.Servers) != 3 || m.Servers[0].Name != "alpha" || m.Servers[2].Name != "gamma" {
		t.Fatalf("%+v", m)
	}
	if len(m.Servers[2].Tools) != 0 || len(m.Servers[1].ConfigHash) != 64 {
		t.Fatalf("%+v", m)
	}
	f.assertNothingStarted(t, "manifest")
	if strings.Contains(body, f.dir) && strings.Contains(body, "NODE_TEST_DIR=") {
		t.Fatal("env leaked")
	}
}

func TestConfigHash(t *testing.T) {
	a := ServerConfig{Command: "/bin/x", Args: []string{"1"}, Env: map[string]string{"A": "secret1", "B": "2"}, Tools: []string{"t"}}
	b := a
	b.Env = map[string]string{"B": "other", "A": "other"}
	if a.ConfigHash() != b.ConfigHash() {
		t.Fatal("env values must not affect hash")
	}
	b.Env["C"] = "x"
	if a.ConfigHash() == b.ConfigHash() {
		t.Fatal("env keys must affect hash")
	}
	c := a
	c.Tools = []string{"t", "u"}
	if a.ConfigHash() == c.ConfigHash() {
		t.Fatal("tools must affect hash")
	}
}

func TestChildEnvNotInherited(t *testing.T) {
	t.Setenv("NODE_SENTINEL", "leak")
	f := newFixture(t, func(c *Config) {
		s := c.Servers["alpha"]
		envFile := filepath.Join(filepath.Dir(c.TokenFile), "alpha.env")
		writeFile(t, envFile, "# c\nFROM_FILE=1\n\n", 0o600)
		s.EnvFile = envFile
		c.Servers["alpha"] = s
	})
	f.serve()
	cs, _ := f.mcpSession("alpha", clientOpts{})
	r, err := call(cs, context.Background(), "envkeys", nil)
	if err != nil {
		t.Fatal(err)
	}
	keys := textOf(r)
	if strings.Contains(keys, "NODE_SENTINEL") || strings.Contains(keys, "HOME") || !strings.Contains(keys, "FROM_FILE") || !strings.Contains(keys, "NODE_TEST_CHILD") {
		t.Fatalf("unexpected child env keys: %s", keys)
	}
}

func TestCrashDuringCallNoRetryThenRestart(t *testing.T) {
	f := newFixture(t, nil)
	f.serve()
	cs, _ := f.mcpSession("alpha", clientOpts{})
	ctx := context.Background()
	if _, err := call(cs, ctx, "echo", map[string]any{"text": "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(cs, ctx, "crash", nil); err == nil {
		t.Fatal("crash call reported success")
	}
	n := 0
	for _, c := range f.callsOf("alpha") {
		if c == "crash" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("crash dispatched %d times", n)
	}
	// Next call restarts the child (backoff 0 in fixture).
	r, err := call(cs, ctx, "echo", map[string]any{"text": "b"})
	if err != nil || textOf(r) != "echo:b" {
		t.Fatalf("after crash: %v", err)
	}
	if f.starts["alpha"].Load() != 2 {
		t.Fatalf("starts=%d", f.starts["alpha"].Load())
	}
	if f.sup.Running() != 1 {
		t.Fatalf("running=%d", f.sup.Running())
	}
}

func TestRestartBackoff(t *testing.T) {
	f := newFixture(t, nil)
	f.backoff = 400 * time.Millisecond
	f.serve()
	cs, _ := f.mcpSession("alpha", clientOpts{})
	ctx := context.Background()
	call(cs, ctx, "echo", map[string]any{"text": "a"})
	call(cs, ctx, "crash", nil)
	if _, err := call(cs, ctx, "echo", map[string]any{"text": "b"}); err == nil {
		t.Fatal("restart inside backoff window")
	}
	time.Sleep(500 * time.Millisecond)
	if _, err := call(cs, ctx, "echo", map[string]any{"text": "c"}); err != nil {
		t.Fatalf("restart after backoff: %v", err)
	}
	if f.starts["alpha"].Load() != 2 {
		t.Fatalf("starts=%d", f.starts["alpha"].Load())
	}
}

// Client A cancels a long call; client B's concurrent call on the same shared
// child continues and succeeds; the child process survives and sees the cancel.
func TestCancelOneCallOtherContinues(t *testing.T) {
	f := newFixture(t, nil)
	f.serve()
	a, _ := f.mcpSession("alpha", clientOpts{})
	b, _ := f.mcpSession("alpha", clientOpts{})
	ctxA, cancelA := context.WithCancel(context.Background())
	aDone := make(chan error, 1)
	go func() { _, err := call(a, ctxA, "slow", nil); aDone <- err }()
	waitFor(t, func() bool { return len(f.callsOf("alpha")) >= 1 })
	bDone := make(chan *mcp.CallToolResult, 1)
	bErr := make(chan error, 1)
	go func() {
		r, err := call(b, context.Background(), "sleep", map[string]any{"ms": 1200})
		bDone <- r
		bErr <- err
	}()
	waitFor(t, func() bool { return len(f.callsOf("alpha")) >= 2 })
	cancelA()
	if err := <-aDone; err == nil {
		t.Fatal("A's cancelled call returned success")
	}
	waitFor(t, func() bool { _, err := os.Stat(filepath.Join(f.dir, "cancelled-alpha")); return err == nil })
	r := <-bDone
	if err := <-bErr; err != nil || textOf(r) != "slept" {
		t.Fatalf("B affected by A's cancellation: %v", err)
	}
	if f.starts["alpha"].Load() != 1 || f.sup.Running() != 1 {
		t.Fatalf("child restarted: starts=%d running=%d", f.starts["alpha"].Load(), f.sup.Running())
	}
	// Slot released after cancel.
	if _, err := call(a, context.Background(), "echo", map[string]any{"text": "z"}); err != nil {
		t.Fatal(err)
	}
}

func TestIdleStopSkipsInflight(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.IdleTimeout = Duration(300 * time.Millisecond) })
	f.serve()
	cs, _ := f.mcpSession("alpha", clientOpts{})
	done := make(chan error, 1)
	go func() { _, err := call(cs, context.Background(), "sleep", map[string]any{"ms": 1500}); done <- err }()
	waitFor(t, func() bool { return len(f.callsOf("alpha")) == 1 })
	time.Sleep(900 * time.Millisecond) // three idle periods while in flight
	if f.sup.Running() != 1 {
		t.Fatal("process stopped while a call was in flight")
	}
	if err := <-done; err != nil {
		t.Fatalf("in-flight call failed: %v", err)
	}
	// Now idle: stopped within a few periods.
	waitFor(t, func() bool { return f.sup.Running() == 0 })
	// Next call lazily restarts.
	if _, err := call(cs, context.Background(), "echo", map[string]any{"text": "again"}); err != nil {
		t.Fatal(err)
	}
	if f.starts["alpha"].Load() != 2 {
		t.Fatalf("starts=%d", f.starts["alpha"].Load())
	}
}

func TestMaxProcesses(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxProcesses = 1 })
	f.serve()
	a, _ := f.mcpSession("alpha", clientOpts{})
	b, _ := f.mcpSession("beta", clientOpts{})
	if _, err := call(a, context.Background(), "echo", map[string]any{"text": "1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := call(b, context.Background(), "echo", map[string]any{"text": "2"}); err == nil {
		t.Fatal("process limit not enforced")
	}
	if f.starts["beta"].Load() != 0 {
		t.Fatal("beta started above limit")
	}
}

func TestMaxConcurrencyBusy(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		s := c.Servers["beta"]
		s.Tools = []string{"echo", "sleep"}
		c.Servers["beta"] = s
	})
	f.queueWait = 300 * time.Millisecond
	f.serve()
	a, _ := f.mcpSession("beta", clientOpts{})
	b, _ := f.mcpSession("beta", clientOpts{})
	done := make(chan error, 1)
	go func() { _, err := call(a, context.Background(), "sleep", map[string]any{"ms": 3000}); done <- err }()
	waitFor(t, func() bool { return len(f.callsOf("beta")) == 1 })
	t0 := time.Now()
	if _, err := call(b, context.Background(), "echo", map[string]any{"text": "x"}); err == nil {
		t.Fatal("second call ran beyond max_concurrency=1")
	}
	if time.Since(t0) > 3*time.Second {
		t.Fatal("waited too long")
	}
	f.stop() // cancels the long call
	<-done
}

func TestCallTimeout(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		s := c.Servers["alpha"]
		s.CallTimeout = Duration(300 * time.Millisecond)
		c.Servers["alpha"] = s
	})
	f.serve()
	cs, _ := f.mcpSession("alpha", clientOpts{})
	t0 := time.Now()
	if _, err := call(cs, context.Background(), "slow", nil); err == nil || time.Since(t0) > 5*time.Second {
		t.Fatal("call_timeout not enforced")
	}
	waitFor(t, func() bool { _, err := os.Stat(filepath.Join(f.dir, "cancelled-alpha")); return err == nil })
}

func TestShutdownTerminatesChildren(t *testing.T) {
	f := newFixture(t, nil)
	f.serve()
	cs, _ := f.mcpSession("alpha", clientOpts{})
	call(cs, context.Background(), "echo", map[string]any{"text": "x"})
	if f.sup.Running() != 1 {
		t.Fatal("expected a child")
	}
	f.stop()
	if f.sup.Running() != 0 {
		t.Fatal("child survived shutdown")
	}
	if _, err := f.sup.Call(context.Background(), "alpha", "echo", nil); err == nil {
		t.Fatal("call accepted after shutdown")
	}
}

func TestStderrLogPrivateAndNoPayloadInNodeLog(t *testing.T) {
	f := newFixture(t, nil)
	f.serve()
	cs, _ := f.mcpSession("alpha", clientOpts{})
	call(cs, context.Background(), "echo", map[string]any{"text": "PAYLOAD-MARKER"})
	l := f.logBuf.String()
	if strings.Contains(l, "PAYLOAD-MARKER") || strings.Contains(l, testToken) || strings.Contains(l, "Bearer") {
		t.Fatalf("sensitive data in node log: %s", l)
	}
	if !strings.Contains(l, "tool=echo") || !strings.Contains(l, "server=alpha") {
		t.Fatalf("call not logged: %s", l)
	}
	p := filepath.Join(filepath.Dir(f.cfg.TSNetStateDir), "logs", "alpha.stderr.log")
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("stderr log: %v", err)
	}
}

func TestCappedLogTruncates(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.log")
	w, err := newCappedLog(p)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	chunk := make([]byte, 1<<20)
	for i := 0; i < 7; i++ {
		w.Write(chunk)
	}
	fi, _ := os.Stat(p)
	if fi.Size() > maxStderrLog {
		t.Fatalf("size %d", fi.Size())
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

var _ sync.Mutex
