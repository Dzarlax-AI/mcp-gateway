package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func probeFile(t *testing.T, dir string, doc map[string]any, mode os.FileMode) string {
	t.Helper()
	b, _ := json.Marshal(doc)
	p := filepath.Join(dir, "server.json")
	writeFile(t, p, string(b), mode)
	return p
}

func probeDoc(t *testing.T, dir, name string) map[string]any {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"description": "d", "command": exe,
		"env": map[string]string{"NODE_TEST_CHILD": name, "NODE_TEST_DIR": dir}}
}

func TestProbeListsToolsWithoutCalling(t *testing.T) {
	dir := t.TempDir()
	sc, err := ReadServerFile(probeFile(t, dir, probeDoc(t, dir, "probe1"), 0o600))
	if err != nil {
		t.Fatal(err)
	}
	if sc.Tools != nil {
		t.Fatal("tools must stay optional")
	}
	tools, err := ProbeServer(context.Background(), sc)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, tl := range tools {
		names[tl.Name] = tl.Description
	}
	if names["echo"] != "synthetic echo" || len(names) < 5 {
		t.Fatalf("tools = %v", names)
	}
	if got := (&fixture{dir: dir}).callsOf("probe1"); len(got) != 0 {
		t.Fatalf("probe invoked tools: %v", got)
	}
}

func TestProbeRejectsBadFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadServerFile(probeFile(t, dir, probeDoc(t, dir, "x"), 0o644)); err == nil {
		t.Fatal("0644 accepted")
	}
	doc := probeDoc(t, dir, "x")
	doc["bogus"] = "SECRETVALUE"
	_, err := ReadServerFile(probeFile(t, dir, doc, 0o600))
	if err == nil || strings.Contains(err.Error(), "SECRETVALUE") {
		t.Fatalf("unknown field: %v", err)
	}
	doc = probeDoc(t, dir, "x")
	doc["command"] = "relative/cmd"
	if _, err := ReadServerFile(probeFile(t, dir, doc, 0o600)); err == nil {
		t.Fatal("relative command accepted")
	}
	doc = probeDoc(t, dir, "x")
	doc["tools"] = []string{"bad name!"}
	if _, err := ReadServerFile(probeFile(t, dir, doc, 0o600)); err == nil {
		t.Fatal("invalid tool name accepted")
	}
	if _, err := ReadServerFile(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestProbeTimeoutKillsChild(t *testing.T) {
	old := probeTimeout
	probeTimeout = 700 * time.Millisecond
	t.Cleanup(func() { probeTimeout = old })
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	doc := map[string]any{"command": "/bin/sh", "args": []string{"-c", "echo $$ > " + pidFile + "; exec sleep 60"}}
	sc, err := ReadServerFile(probeFile(t, dir, doc, 0o600))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = ProbeServer(context.Background(), sc)
	if err == nil || time.Since(start) > 8*time.Second {
		t.Fatalf("err=%v after %v", err, time.Since(start))
	}
	raw, rerr := os.ReadFile(pidFile)
	if rerr != nil {
		t.Fatal("child never started")
	}
	var pid int
	for _, c := range strings.TrimSpace(string(raw)) {
		pid = pid*10 + int(c-'0')
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("probe child still alive after timeout")
}

func TestProbeEnvNotInherited(t *testing.T) {
	t.Setenv("NODE_PROBE_LEAK", "leak")
	dir := t.TempDir()
	sc, err := ReadServerFile(probeFile(t, dir, probeDoc(t, dir, "probe2"), 0o600))
	if err != nil {
		t.Fatal(err)
	}
	env, err := sc.ChildEnv()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range env {
		if strings.HasPrefix(e, "NODE_PROBE_LEAK") {
			t.Fatal("environment inherited")
		}
	}
}

func TestProbeCtxErrorDistinguishesCancel(t *testing.T) {
	if ctxError(context.Background()) != nil {
		t.Fatal("live context reported an error")
	}
	c, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ctxError(c); err == nil || err.Error() != "probe: canceled" {
		t.Fatalf("cancel: %v", err)
	}
	d, cancel2 := context.WithTimeout(context.Background(), -1)
	defer cancel2()
	if err := ctxError(d); err == nil || err.Error() != "probe: timed out" {
		t.Fatalf("deadline: %v", err)
	}
}
