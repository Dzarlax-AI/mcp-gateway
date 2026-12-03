package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKeygenAndSPKI(t *testing.T) {
	p := filepath.Join(t.TempDir(), "k.pem")
	pin, err := GenerateKeyFile(p)
	if err != nil || len(pin) != 64 {
		t.Fatal(err, pin)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatal("key mode")
	}
	k, err := LoadKeyFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if h, _ := SPKIHash(&k.PublicKey); h != pin {
		t.Fatal("spki mismatch")
	}
	if _, err := GenerateKeyFile(p); err == nil {
		t.Fatal("overwrite allowed")
	}
	os.Chmod(p, 0o644)
	if _, err := LoadKeyFile(p); err == nil {
		t.Fatal("wide key mode accepted")
	}
}

func TestConfigRejects(t *testing.T) {
	f := newFixture(t, nil)
	base, _ := json.Marshal(f.cfg)
	write := func(doc string, mode os.FileMode) string {
		p := filepath.Join(t.TempDir(), "c.json")
		writeFile(t, p, doc, mode)
		return p
	}
	if _, err := LoadConfig(write(string(base), 0o600)); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if _, err := LoadConfig(write(string(base), 0o640)); err == nil {
		t.Fatal("wide config mode accepted")
	}
	mut := func(fn func(m map[string]any)) string {
		var m map[string]any
		json.Unmarshal(base, &m)
		fn(m)
		b, _ := json.Marshal(m)
		return write(string(b), 0o600)
	}
	srv := func(m map[string]any, n string) map[string]any {
		return m["servers"].(map[string]any)[n].(map[string]any)
	}
	cases := map[string]func(m map[string]any){
		"dotted node name":  func(m map[string]any) { m["node_name"] = "mac.mini" },
		"node name spaces":  func(m map[string]any) { m["node_name"] = "mac mini" },
		"node name leading": func(m map[string]any) { m["node_name"] = "-mac" },
		"unknown field":     func(m map[string]any) { m["bogus"] = 1 },
		"no tags":           func(m map[string]any) { m["allowed_peer_tags"] = []string{} },
		"no nodes":          func(m map[string]any) { m["allowed_peer_node_ids"] = []string{} },
		"bad pin":           func(m map[string]any) { m["gateway_spki_sha256"] = []string{"ABC"} },
		"relative command":  func(m map[string]any) { srv(m, "alpha")["command"] = "bin/x" },
		"missing tools":     func(m map[string]any) { delete(srv(m, "alpha"), "tools") },
		"bad server name":   func(m map[string]any) { m["servers"].(map[string]any)["a.b"] = srv(m, "alpha") },
		"bad env name":      func(m map[string]any) { srv(m, "alpha")["env"] = map[string]string{"a b": "x"} },
		"short token file":  nil,
		"wide state dir":    nil,
	}
	for name, fn := range cases {
		if fn == nil {
			continue
		}
		if _, err := LoadConfig(mut(fn)); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
	// Short token and wide dirs.
	writeFile(t, f.cfg.TokenFile, "short\n", 0o600)
	if _, err := ReadToken(f.cfg.TokenFile); err == nil || strings.Contains(err.Error(), "short") && !strings.Contains(err.Error(), "token_file") {
		t.Fatalf("short token: %v", err)
	}
	writeFile(t, f.cfg.TokenFile, testToken+"\n", 0o600)
	if tok, err := ReadToken(f.cfg.TokenFile); err != nil || string(tok) != testToken {
		t.Fatalf("token trim: %v", err)
	}
	os.Chmod(f.cfg.TSNetStateDir, 0o755)
	if err := f.cfg.Validate(); err == nil || !strings.Contains(err.Error(), "tsnet_state_dir") {
		t.Fatalf("wide state dir: %v", err)
	}
}

func TestConfigErrorsDoNotEchoSecrets(t *testing.T) {
	f := newFixture(t, nil)
	s := f.cfg.Servers["alpha"]
	s.Env = map[string]string{"bad name": "SUPER-SECRET-VALUE"}
	f.cfg.Servers["alpha"] = s
	err := f.cfg.Validate()
	if err == nil || strings.Contains(err.Error(), "SUPER-SECRET-VALUE") {
		t.Fatalf("err=%v", err)
	}
	envFile := filepath.Join(f.dir, "e.env")
	writeFile(t, envFile, "NOT A VALID LINE WITH SUPER-SECRET-VALUE\n", 0o600)
	s.Env = nil
	s.EnvFile = envFile
	if _, err := s.ChildEnv(); err == nil || strings.Contains(err.Error(), "SUPER-SECRET-VALUE") {
		t.Fatalf("env file error: %v", err)
	}
}

func TestDefaults(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		for n, s := range c.Servers {
			s.MaxConcurrency = 0
			s.CallTimeout = 0
			c.Servers[n] = s
		}
		c.IdleTimeout, c.MaxProcesses = 0, 0
	})
	s := f.cfg.Servers["alpha"]
	if s.MaxConcurrency != 1 || s.CallTimeout != Duration(DefaultCallTimeout) || f.cfg.MaxProcesses != 8 || f.cfg.IdleTimeout != Duration(DefaultIdleTimeout) {
		t.Fatalf("defaults: %+v", s)
	}
}
