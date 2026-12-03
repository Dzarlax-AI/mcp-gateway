package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestEnvFileLimits(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "e.env")
	secret := "TOPSECRETVALUE"
	cases := map[string]string{
		"long line": "K=" + strings.Repeat("a", maxEnvLineBytes+10) + "\n",
		"huge file": strings.Repeat("A=1\n", maxEnvFileBytes/4+10),
		"nul value": "K=" + secret + "\x00x\n",
		"nul key":   "K\x00=" + secret + "\n",
	}
	for name, body := range cases {
		writeFile(t, p, body, 0o600)
		_, err := ReadEnvFile(p)
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("%s: error echoes value", name)
		}
	}
	writeFile(t, p, "A=1\nB=two=2\n", 0o600)
	m, err := ReadEnvFile(p)
	if err != nil || m["A"] != "1" || m["B"] != "two=2" {
		t.Fatalf("valid file: %v %v", m, err)
	}
}

func TestStrictFileChecks(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	writeFile(t, real, "x", 0o600)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := CheckPrivateFile(link); err == nil {
		t.Fatal("symlinked file accepted")
	}
	d := filepath.Join(dir, "d")
	os.Mkdir(d, 0o700)
	dl := filepath.Join(dir, "dl")
	os.Symlink(d, dl)
	if err := CheckPrivateDir(dl); err == nil {
		t.Fatal("symlinked dir accepted")
	}
	if err := CheckPrivateDir(d); err != nil {
		t.Fatal(err)
	}
}

func TestCommandMustNotBeWritable(t *testing.T) {
	f := newFixture(t, nil)
	exe := filepath.Join(f.dir, "bin")
	writeFile(t, exe, "#!/bin/sh\n", 0o755)
	s := f.cfg.Servers["alpha"]
	s.Command = exe
	f.cfg.Servers["alpha"] = s
	if err := f.cfg.Validate(); err != nil {
		t.Fatalf("0755 own binary rejected: %v", err)
	}
	os.Chmod(exe, 0o775)
	if err := f.cfg.Validate(); err == nil || !strings.Contains(err.Error(), "command") {
		t.Fatalf("group-writable binary accepted: %v", err)
	}
	os.Chmod(exe, 0o757)
	if err := f.cfg.Validate(); err == nil {
		t.Fatal("world-writable binary accepted")
	}
}

func TestDuplicateJSONKeys(t *testing.T) {
	if rejectDuplicateKeys([]byte(`{"a":1,"b":{"c":1,"c":2}}`)) == nil {
		t.Fatal("nested duplicate accepted")
	}
	if rejectDuplicateKeys([]byte(`{"a":1,"a":2}`)) == nil {
		t.Fatal("duplicate accepted")
	}
	if err := rejectDuplicateKeys([]byte(`{"a":[{"x":1},{"x":2}],"b":{"x":1}}`)); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, nil)
	p := filepath.Join(f.dir, "dup.json")
	writeFile(t, p, `{"node_name":"a","node_name":"b"}`, 0o600)
	if _, err := LoadConfig(p); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("LoadConfig: %v", err)
	}
}

// Concurrent calls race Shutdown: afterwards no child may be alive or started.
func TestShutdownRacesCalls(t *testing.T) {
	for round := 0; round < 5; round++ {
		f := newFixture(t, nil)
		f.serve()
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				name := []string{"alpha", "beta"}[i%2]
				f.sup.Call(context.Background(), name, "echo", []byte(`{"text":"x"}`))
			}(i)
		}
		time.Sleep(time.Duration(round*15) * time.Millisecond)
		f.sup.Shutdown()
		if f.sup.Running() != 0 {
			t.Fatalf("round %d: live children after Shutdown", round)
		}
		before := f.starts["alpha"].Load() + f.starts["beta"].Load()
		wg.Wait()
		if f.sup.Running() != 0 {
			t.Fatalf("round %d: child alive after calls drained", round)
		}
		if after := f.starts["alpha"].Load() + f.starts["beta"].Load(); after != before {
			t.Fatalf("round %d: child started after Shutdown", round)
		}
		if _, err := f.sup.Call(context.Background(), "alpha", "echo", nil); err == nil {
			t.Fatal("call accepted after Shutdown")
		}
	}
}

func TestStartDoesNotBlockOthersAndHonoursContext(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		s := c.Servers["beta"]
		s.Env = map[string]string{"NODE_TEST_CHILD": "hang", "NODE_TEST_DIR": c.TSNetStateDir, "NODE_TEST_HANG": "1"}
		s.CallTimeout = Duration(600 * time.Millisecond)
		s.MaxConcurrency = 4
		c.Servers["beta"] = s
	})
	f.serve()
	// Two callers wait on a hanging start; both return near their timeout.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	t0 := time.Now()
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = f.sup.Call(context.Background(), "beta", "echo", []byte(`{"text":"x"}`))
		}()
	}
	// While beta is starting, alpha is unaffected.
	if _, err := f.sup.Call(context.Background(), "alpha", "echo", []byte(`{"text":"x"}`)); err != nil {
		t.Fatalf("other server blocked: %v", err)
	}
	wg.Wait()
	if time.Since(t0) > 5*time.Second {
		t.Fatal("callers did not honour their context")
	}
	for _, e := range errs {
		if e == nil {
			t.Fatal("call to hanging server succeeded")
		}
	}
	waitFor(t, func() bool { return f.sup.Running() == 1 }) // only alpha; hung child reaped
}

func TestCrashedChildIsReaped(t *testing.T) {
	f := newFixture(t, nil)
	f.serve()
	cs, _ := f.mcpSession("alpha", clientOpts{})
	call(cs, context.Background(), "echo", map[string]any{"text": "a"})
	st := f.sup.servers["alpha"]
	st.mu.Lock()
	pid := st.p.cmd.Process.Pid
	st.mu.Unlock()
	call(cs, context.Background(), "crash", nil)
	// A zombie would still answer signal 0; a reaped process does not.
	waitFor(t, func() bool { return syscall.Kill(pid, 0) == syscall.ESRCH })
	waitFor(t, func() bool { return f.sup.Running() == 0 })
}

func TestChildRPCErrorDistinguished(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		s := c.Servers["alpha"]
		s.Tools = append(s.Tools, "rpcerr")
		c.Servers["alpha"] = s
	})
	f.serve()
	_, err := f.sup.Call(context.Background(), "alpha", "rpcerr", nil)
	if err == nil || err == ErrProcessFailed || !isRPCError(err) {
		t.Fatalf("want child rpc error, got %v", err)
	}
	if f.sup.Running() != 1 || f.starts["alpha"].Load() != 1 {
		t.Fatal("child should still be alive")
	}
	// Process failure is a different category.
	_, err = f.sup.Call(context.Background(), "alpha", "crash", nil)
	if err == nil || isRPCError(err) {
		t.Fatalf("crash must not look like a child rpc error: %v", err)
	}
	l := f.logBuf.String()
	_ = l
}

func TestRPCErrorLogCategory(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		s := c.Servers["alpha"]
		s.Tools = append(s.Tools, "rpcerr")
		c.Servers["alpha"] = s
	})
	f.serve()
	cs, _ := f.mcpSession("alpha", clientOpts{})
	call(cs, context.Background(), "rpcerr", nil)
	if !strings.Contains(f.logBuf.String(), "status=child_error") {
		t.Fatalf("log: %s", f.logBuf.String())
	}
}

// max_concurrency > 1: the operator asserts concurrency tolerance; the slot of
// a cancelled call is held for CancelGrace and the child is not killed.
func TestCancelKeepsSlotForGraceWhenConcurrent(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		s := c.Servers["alpha"]
		s.MaxConcurrency = 1 + 1
		c.Servers["alpha"] = s
	})
	f.cancelGrace, f.cancelGraceSet = 700*time.Millisecond, true
	f.serve()
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		wg.Add(1)
		go func() { defer wg.Done(); f.sup.Call(ctx, "alpha", "slow", nil) }()
	}
	wg.Wait()
	t0 := time.Now()
	if _, err := f.sup.Call(context.Background(), "alpha", "echo", []byte(`{"text":"x"}`)); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d < 300*time.Millisecond {
		t.Fatalf("slots released after %v, grace not held", d)
	}
	if f.starts["alpha"].Load() != 1 {
		t.Fatal("child must not be restarted when max_concurrency > 1")
	}
}

// max_concurrency == 1: a cancelled call whose tool ignores cancellation must
// never overlap the next call; the child is killed and restarted.
func TestCancelKillsChildWhenSerial(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		s := c.Servers["alpha"]
		s.MaxConcurrency = 1
		s.Tools = append(s.Tools, "stubborn")
		c.Servers["alpha"] = s
	})
	f.cancelGrace, f.cancelGraceSet = 10*time.Second, true // must not be what releases the slot
	f.serve()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := f.sup.Call(ctx, "alpha", "stubborn", nil); err == nil {
		t.Fatal("expected timeout")
	}
	t0 := time.Now()
	r, err := f.sup.Call(context.Background(), "alpha", "echo", []byte(`{"text":"x"}`))
	if err != nil || textOf(r) != "echo:x" {
		t.Fatalf("second call: %v", err)
	}
	if time.Since(t0) > 5*time.Second {
		t.Fatal("slot held on a timer instead of kill")
	}
	if f.starts["alpha"].Load() != 2 {
		t.Fatalf("starts=%d, child not restarted", f.starts["alpha"].Load())
	}
	time.Sleep(1800 * time.Millisecond) // past the stubborn tool's end
	if _, err := os.Stat(filepath.Join(f.dir, "stubborn-done-alpha")); err == nil {
		t.Fatal("abandoned request kept running in the child")
	}
	if got := f.callsOf("alpha"); len(got) != 2 || got[0] != "stubborn" || got[1] != "echo" {
		t.Fatalf("child call log: %v", got)
	}
}

// A child that exits right after initialize must not be published or reused.
func TestDeadChildNeverPublished(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		s := c.Servers["beta"]
		s.Env = map[string]string{"NODE_TEST_CHILD": "beta", "NODE_TEST_DIR": c.TSNetStateDir, "NODE_TEST_EXIT_AFTER_INIT": "1"}
		c.Servers["beta"] = s
	})
	f.serve()
	// Force the watcher to run before the child would be published.
	f.sup.testAfterSpawn = func(p *proc) {
		select {
		case <-p.exited:
		case <-time.After(5 * time.Second):
		}
	}
	if _, err := f.sup.Call(context.Background(), "beta", "echo", []byte(`{"text":"x"}`)); err == nil {
		t.Fatal("call on dead child succeeded")
	}
	st := f.sup.servers["beta"]
	st.mu.Lock()
	published := st.p != nil
	st.mu.Unlock()
	if published {
		t.Fatal("dead session published")
	}
	// The next call restarts the child (backoff 0) instead of reusing it.
	f.sup.Call(context.Background(), "beta", "echo", []byte(`{"text":"x"}`))
	if f.starts["beta"].Load() != 2 {
		t.Fatalf("starts=%d, expected restart", f.starts["beta"].Load())
	}
	waitFor(t, func() bool { return f.sup.Running() == 0 })
}

func TestListToolsTakesSlot(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		s := c.Servers["alpha"]
		s.MaxConcurrency = 1
		c.Servers["alpha"] = s
	})
	f.queueWait = 200 * time.Millisecond
	f.serve()
	go f.sup.Call(context.Background(), "alpha", "sleep", []byte(`{"ms":1500}`))
	waitFor(t, func() bool { return len(f.callsOf("alpha")) == 1 })
	if _, err := f.sup.ListTools(context.Background(), "alpha"); err == nil {
		t.Fatal("tools/list bypassed max_concurrency")
	}
}

type slowIdent struct {
	started atomic.Int32
	release chan struct{}
}

func (s *slowIdent) WhoIs(ctx context.Context, remote string) (string, []string, error) {
	s.started.Add(1)
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	return "nodeGATEWAY", []string{"tag:mcp-gateway"}, nil
}

func TestGuardBoundsPendingChecks(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	id := &slowIdent{release: make(chan struct{})}
	f := newFixture(t, nil)
	g := NewGuardListener(ln, id, []string{"nodeGATEWAY"}, []string{"tag:mcp-gateway"}, f.node0Logger())
	defer g.Close()
	var conns []net.Conn
	for i := 0; i < maxPendingChecks+8; i++ {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	time.Sleep(300 * time.Millisecond)
	if n := id.started.Load(); n != maxPendingChecks {
		t.Fatalf("WhoIs started %d times, want bound %d", n, maxPendingChecks)
	}
	// Excess connections were closed by the guard.
	closed := 0
	for _, c := range conns {
		c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		if _, err := c.Read(make([]byte, 1)); err != nil && !isTimeout(err) {
			closed++
		}
	}
	if closed != 8 {
		t.Fatalf("closed=%d want 8", closed)
	}
	close(id.release)
}

func isTimeout(err error) bool {
	ne, ok := err.(net.Error)
	return ok && ne.Timeout()
}

func TestNodeNameAndImporterLimits(t *testing.T) {
	f := newFixture(t, nil)
	check := func(name string, mod func(c *Config), wantErr string) {
		t.Helper()
		c := *f.cfg
		c.Servers = map[string]ServerConfig{}
		for k, v := range f.cfg.Servers {
			c.Servers[k] = v
		}
		mod(&c)
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("%s: err=%v want %q", name, err, wantErr)
		}
	}
	check("description", func(c *Config) {
		s := c.Servers["beta"]
		s.Description = strings.Repeat("d", MaxDescriptionBytes+1)
		c.Servers["beta"] = s
	}, "description")
	check("tools count", func(c *Config) {
		s := c.Servers["beta"]
		s.Tools = nil
		for i := 0; i <= MaxToolsPerServer; i++ {
			s.Tools = append(s.Tools, "t"+strings.Repeat("x", i%5)+string(rune('a'+i%26))+strings.Repeat("y", i/26))
		}
		c.Servers["beta"] = s
	}, "tools")
	check("tool name", func(c *Config) {
		s := c.Servers["beta"]
		s.Tools = []string{"bad name"}
		c.Servers["beta"] = s
	}, "tools")
	check("tool name leading dot", func(c *Config) {
		s := c.Servers["beta"]
		s.Tools = []string{".x"}
		c.Servers["beta"] = s
	}, "tools")
	check("too many servers", func(c *Config) {
		for i := 0; i <= MaxServers; i++ {
			c.Servers[fmt.Sprintf("s%d", i)] = c.Servers["beta"]
		}
	}, "servers")
	// Every per-field limit at its maximum still overflows the importer's
	// manifest size, so the serialized manifest itself is bounded.
	check("manifest size", func(c *Config) {
		base := c.Servers["beta"]
		base.Description = strings.Repeat("d", MaxDescriptionBytes)
		base.Tools = nil
		for i := 0; i < MaxToolsPerServer; i++ {
			base.Tools = append(base.Tools, fmt.Sprintf("tool_%011d", i))
		}
		c.Servers = map[string]ServerConfig{}
		for i := 0; i < MaxServers; i++ {
			c.Servers[fmt.Sprintf("s%d", i)] = base
		}
	}, "manifest")
	// A manifest just under the size limit is accepted.
	{
		c := *f.cfg
		base := f.cfg.Servers["beta"]
		base.Description = strings.Repeat("d", MaxDescriptionBytes)
		base.Tools = nil
		for i := 0; i < MaxToolsPerServer; i++ {
			base.Tools = append(base.Tools, fmt.Sprintf("tool_%011d", i))
		}
		c.Servers = map[string]ServerConfig{}
		n := 0
		for {
			c.Servers[fmt.Sprintf("s%d", n)] = base
			b, _ := json.Marshal(buildManifest(&c))
			if len(b)+1 > MaxManifestBytes {
				delete(c.Servers, fmt.Sprintf("s%d", n))
				break
			}
			n++
		}
		if n == 0 || n >= MaxServers {
			t.Fatalf("boundary fixture has %d servers", n)
		}
		if err := c.Validate(); err != nil {
			t.Fatalf("manifest under the limit rejected: %v", err)
		}
	}
	// Exactly at the limits is accepted.
	c := *f.cfg
	c.Servers = map[string]ServerConfig{"beta": f.cfg.Servers["beta"]}
	s := c.Servers["beta"]
	s.Description = strings.Repeat("d", MaxDescriptionBytes)
	s.Tools = []string{"a.b:c-d_e"}
	c.Servers["beta"] = s
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestConfigTrailingData(t *testing.T) {
	f := newFixture(t, nil)
	base, _ := json.Marshal(f.cfg)
	p := filepath.Join(f.dir, "c.json")
	for _, tail := range []string{"}", "]", " {}", "x", "\n\n  \t\n"} {
		writeFile(t, p, string(base)+tail, 0o600)
		_, err := LoadConfig(p)
		if tail == "\n\n  \t\n" {
			if err != nil {
				t.Fatalf("trailing whitespace rejected: %v", err)
			}
			continue
		}
		if err == nil {
			t.Fatalf("trailing %q accepted", tail)
		}
	}
}

func TestHostAllowedUsesActualFQDN(t *testing.T) {
	f := newFixture(t, nil)
	f.serve()
	n := f.node
	n.fqdn = atomic.Value{} // unknown FQDN
	for h, want := range map[string]bool{
		"mcp-node": true, "MCP-NODE:443": true, "mcp-node:80": false,
		"mcp-node.other.ts.net": false, testHost: false, "": false,
	} {
		if got := n.hostAllowed(h); got != want {
			t.Fatalf("no fqdn: %q got %v", h, got)
		}
	}
	n.SetFQDN(testHost + ".")
	for h, want := range map[string]bool{
		"mcp-node": true, testHost: true, strings.ToUpper(testHost) + ":443": true,
		"mcp-node.other.ts.net": false, "x." + testHost: false, testHost + ".": false,
	} {
		if got := n.hostAllowed(h); got != want {
			t.Fatalf("fqdn: %q got %v", h, got)
		}
	}
}

func TestHTTPServerTimeouts(t *testing.T) {
	f := newFixture(t, nil)
	f.serve()
	if f.httpSrv.ReadTimeout != RequestReadTimeout || f.httpSrv.WriteTimeout != 0 {
		t.Fatal("ReadTimeout must be set and WriteTimeout must not be (streamed responses)")
	}
}

// A child that stops reading stdin blocks the pipe write of a large request.
// The watchdog kills it, the call fails within a bound, the slot is released
// and Shutdown completes.
func TestBlockedStdinWriteWatchdog(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		s := c.Servers["alpha"]
		s.MaxConcurrency = 2
		s.CallTimeout = Duration(700 * time.Millisecond)
		s.Tools = append(s.Tools, "freeze")
		c.Servers["alpha"] = s
	})
	f.cancelGrace, f.cancelGraceSet = 0, true
	f.serve()
	f.sup.WatchdogMargin = 300 * time.Millisecond
	// Freeze the child (it SIGSTOPs itself); this call times out. With
	// max_concurrency 2 the child is kept.
	f.sup.Call(context.Background(), "alpha", "freeze", nil)
	if f.sup.Running() != 1 {
		t.Fatal("expected frozen child to remain")
	}
	big := []byte(`{"text":"` + strings.Repeat("a", 1<<20) + `"}`)
	t0 := time.Now()
	_, err := f.sup.Call(context.Background(), "alpha", "echo", big)
	if err == nil {
		t.Fatal("call to frozen child succeeded")
	}
	if d := time.Since(t0); d > 5*time.Second {
		t.Fatalf("call returned after %v", d)
	}
	st := f.sup.servers["alpha"]
	waitFor(t, func() bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		return st.inflight == 0 && len(st.sem) == 0
	})
	done := make(chan struct{})
	go func() { f.sup.Shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("Shutdown hung")
	}
	if f.sup.Running() != 0 {
		t.Fatal("child alive after Shutdown")
	}
}
