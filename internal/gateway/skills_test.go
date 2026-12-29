package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mcp-gateway/internal/audit"
	"mcp-gateway/internal/config"
	"mcp-gateway/internal/skills"
)

const otherToken = "synthetic-other-token-1234567"

type fakeSkills struct {
	snapshot atomic.Pointer[skills.Snapshot]
}

func (f *fakeSkills) Current() *skills.Snapshot { return f.snapshot.Load() }

// syntheticSkill builds a consistent entry the way the loader does.
func syntheticSkill(name string, files map[string]string) skills.Skill {
	header, _ := json.Marshal(map[string]any{"name": name, "description": "Synthetic & <safe> " + name, "metadata": map[string]any{"version": "1.0"}})
	s := skills.Skill{Name: name, Description: "Synthetic", URI: skills.FileURI(name, skills.EntryFile), Frontmatter: header}
	files[skills.EntryFile] = "---\nname: " + name + "\n---\nbody of " + name + "\n"
	for path, data := range files {
		sum := sha256.Sum256([]byte(data))
		s.Files = append(s.Files, skills.File{Path: path, URI: skills.FileURI(name, path), Digest: "sha256:" + hex.EncodeToString(sum[:]), Size: len(data), MIME: "text/markdown", Data: []byte(data)})
	}
	return s
}

type skillFixture struct {
	*fixture
	source  *fakeSkills
	handler http.Handler
	audit   string
}

func newSkillFixture(t *testing.T) *skillFixture {
	t.Helper()
	t.Setenv("TEST_OTHER_TOKEN", otherToken)
	f := &skillFixture{fixture: newFixture(t), source: &fakeSkills{}, audit: filepath.Join(t.TempDir(), "audit")}
	f.source.snapshot.Store(&skills.Snapshot{Skills: []skills.Skill{
		syntheticSkill("alpha", map[string]string{"docs/guide.md": "guide\n", "blob.bin": "\xff\x00\x01"}),
		syntheticSkill("beta", map[string]string{}),
	}})
	p := f.config.Principals["local"]
	p.SkillAllowlist = []string{"alpha", "not-published"}
	f.config.Principals["local"] = p
	f.config.Principals["other"] = config.Principal{AccessPolicy: config.Restricted, ToolAllowlist: map[string][]string{}, TokenEnv: "TEST_OTHER_TOKEN", SkillAllowlist: []string{"beta"}}
	f.write()
	sink, e := audit.New(f.audit)
	if e != nil {
		t.Fatal(e)
	}
	if f.handler, e = (&Gateway{Path: f.path, Timeout: time.Second, Skills: f.source, Audit: sink}).Handler(); e != nil {
		t.Fatal(e)
	}
	return f
}

const modern, legacy = "2026-07-28", "2025-11-25"

// rpc sends one raw request, so the test sees exactly what is on the wire.
func rpc(t *testing.T, h http.Handler, version, token, method string, params map[string]any) (map[string]any, map[string]any) {
	t.Helper()
	w := send(h, version, token, method, params)
	var out struct{ Result, Error map[string]any }
	if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil {
		t.Fatalf("%s: %d %q", method, w.Code, w.Body)
	}
	return out.Result, out.Error
}
func send(h http.Handler, version, token, method string, params map[string]any) *httptest.ResponseRecorder {
	if params == nil {
		params = map[string]any{}
	}
	r := httptest.NewRequest("POST", "http://gateway.invalid/mcp", nil)
	if version == modern {
		params["_meta"] = map[string]any{"io.modelcontextprotocol/protocolVersion": modern, "io.modelcontextprotocol/clientInfo": map[string]any{"name": "raw", "version": "1"}, "io.modelcontextprotocol/clientCapabilities": map[string]any{}}
		r.Header.Set("Mcp-Method", method)
		if uri, ok := params["uri"].(string); ok && method == "resources/read" {
			r.Header.Set("Mcp-Name", uri)
		}
		if name, ok := params["name"].(string); ok && method == "tools/call" {
			r.Header.Set("Mcp-Name", name)
		}
	}
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("MCP-Protocol-Version", version)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func listed(t *testing.T, h http.Handler, version, token string) []string {
	t.Helper()
	result, failed := rpc(t, h, version, token, "skills/list", nil)
	if failed != nil {
		t.Fatal(failed)
	}
	names := []string{}
	for _, s := range result["skills"].([]any) {
		names = append(names, s.(map[string]any)["frontmatter"].(map[string]any)["name"].(string))
	}
	return names
}

func TestSkillsProtocol(t *testing.T) {
	f := newSkillFixture(t)
	discovered, failed := rpc(t, f.handler, modern, clientToken, "server/discover", nil)
	if failed != nil {
		t.Fatal(failed)
	}
	caps := discovered["capabilities"].(map[string]any)
	extension, ok := caps["extensions"].(map[string]any)["io.modelcontextprotocol/skills"].(map[string]any)
	if !ok || len(extension) != 0 || caps["resources"] == nil || caps["tools"] == nil || caps["logging"] == nil {
		t.Fatalf("capabilities: %v", caps)
	}
	for _, version := range []string{modern, legacy} {
		result, _ := rpc(t, f.handler, version, clientToken, "skills/list", nil)
		if result["resultType"] != "complete" || result["ttlMs"] != 0.0 || result["cacheScope"] != "private" {
			t.Fatalf("%s: %v", version, result)
		}
		if got := listed(t, f.handler, version, clientToken); !reflect.DeepEqual(got, []string{"alpha"}) {
			t.Fatal(version, got)
		}
		entry := result["skills"].([]any)[0].(map[string]any)
		got, failed := rpc(t, f.handler, version, clientToken, "skills/get", map[string]any{"uri": entry["uri"]})
		if failed != nil || !reflect.DeepEqual(got["skill"], entry) || got["resultType"] != "complete" || got["ttlMs"] != 0.0 || got["cacheScope"] != "private" {
			t.Fatal(version, got, failed)
		}
		if entry["frontmatter"].(map[string]any)["description"] != "Synthetic & <safe> alpha" {
			t.Fatal(entry)
		}
		if len(entry["resources"].([]any)) != 3 {
			t.Fatal(entry)
		}
		for _, item := range entry["resources"].([]any) {
			file := item.(map[string]any)
			read, failed := rpc(t, f.handler, version, clientToken, "resources/read", map[string]any{"uri": file["uri"]})
			if failed != nil || read["cacheScope"] != "private" || len(read["contents"].([]any)) != 1 {
				t.Fatal(version, read, failed)
			}
			if version == modern && read["resultType"] != "complete" {
				t.Fatal(read)
			}
			content := read["contents"].([]any)[0].(map[string]any)
			data, isText := content["text"].(string)
			if !isText {
				b, e := base64.StdEncoding.DecodeString(content["blob"].(string))
				if e != nil {
					t.Fatal(e)
				}
				data = string(b)
			}
			sum := sha256.Sum256([]byte(data))
			if content["uri"] != file["uri"] || float64(len(data)) != file["size"] || "sha256:"+hex.EncodeToString(sum[:]) != file["digest"] {
				t.Fatalf("served bytes differ from the entry: %v", file)
			}
		}
	}
}

func TestSkillsAccess(t *testing.T) {
	f := newSkillFixture(t)
	if got := listed(t, f.handler, modern, otherToken); !reflect.DeepEqual(got, []string{"beta"}) {
		t.Fatal(got)
	}
	// Forbidden, unknown, unpublished, supporting-file and malformed addresses are
	// indistinguishable apart from the echoed URI.
	refused := func(token, method, uri string) {
		t.Helper()
		_, failed := rpc(t, f.handler, modern, token, method, map[string]any{"uri": uri})
		want := map[string]any{"code": -32602.0, "message": "Resource not found", "data": map[string]any{"uri": uri}}
		if !reflect.DeepEqual(failed, want) {
			t.Fatalf("%s %s: %v", method, uri, failed)
		}
	}
	for _, method := range []string{"skills/get", "resources/read"} {
		for _, uri := range []string{"skill://gw/beta/SKILL.md", "skill://gw/missing/SKILL.md", "skill://gw/not-published/SKILL.md", "skill://gw/alpha/missing.md",
			"skill://gw/alpha/../beta/SKILL.md", "skill://gw/alpha/%2e%2e/beta/SKILL.md", "skill://gw/alpha", "skill://gw/alpha/", "skill://alpha/SKILL.md", "skill://gw/ALPHA/SKILL.md", "file:///etc/hosts"} {
			refused(clientToken, method, uri)
		}
		refused(otherToken, method, "skill://gw/alpha/SKILL.md")
		refused(otherToken, method, "skill://gw/alpha/docs/guide.md")
	}
	refused(clientToken, "skills/get", "skill://gw/alpha/docs/guide.md")
	if _, failed := rpc(t, f.handler, modern, clientToken, "skills/get", nil); failed["code"] != -32602.0 {
		t.Fatal(failed)
	}
	if _, failed := rpc(t, f.handler, modern, clientToken, "skills/list", map[string]any{"cursor": "x"}); failed["code"] != -32602.0 {
		t.Fatal(failed)
	}
	// The template and the resource list are the same for everyone and name nothing.
	for _, method := range []string{"resources/templates/list", "resources/list"} {
		result, _ := rpc(t, f.handler, modern, otherToken, method, nil)
		b, _ := json.Marshal(result)
		if strings.Contains(string(b), "alpha") || strings.Contains(string(b), "beta") {
			t.Fatal(string(b))
		}
	}
	// Revocation applies to the next request.
	p := f.config.Principals["local"]
	p.SkillAllowlist = nil
	f.config.Principals["local"] = p
	f.write()
	if got := listed(t, f.handler, modern, clientToken); len(got) != 0 {
		t.Fatal(got)
	}
	refused(clientToken, "resources/read", "skill://gw/alpha/SKILL.md")
	refused(clientToken, "skills/get", "skill://gw/alpha/SKILL.md")
	// A skill right never opens a tool.
	result, _ := rpc(t, f.handler, modern, otherToken, "tools/call", map[string]any{"name": "discover_server", "arguments": map[string]any{}})
	b, _ := json.Marshal(result)
	if strings.Contains(string(b), "demo") {
		t.Fatal(string(b))
	}
}

func TestSkillsAudit(t *testing.T) {
	f := newSkillFixture(t)
	for _, uri := range []string{"skill://gw/alpha/SKILL.md", "skill://gw/beta/SKILL.md", "skill://gw/alpha/none.md", "private-marker://x"} {
		rpc(t, f.handler, modern, clientToken, "skills/get", map[string]any{"uri": uri})
	}
	rpc(t, f.handler, modern, clientToken, "resources/read", map[string]any{"uri": "skill://gw/alpha/docs/guide.md"})
	files, _ := filepath.Glob(filepath.Join(f.audit, "*.jsonl"))
	if len(files) != 1 {
		t.Fatal(files)
	}
	b, _ := os.ReadFile(files[0])
	if strings.Contains(string(b), "private-marker") || strings.Contains(string(b), "body of") || strings.Contains(string(b), clientToken) {
		t.Fatal(string(b))
	}
	got := []string{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e audit.Event
		if json.Unmarshal([]byte(line), &e) != nil || e.Kind != "skill" {
			continue
		}
		if e.Principal != "local" || e.Auth != "bearer" || e.Dispatched {
			t.Fatal(line)
		}
		got = append(got, strings.Join([]string{e.Cause, e.Target, e.Outcome, e.Reason}, " "))
	}
	want := []string{"skills/get skill://gw/alpha/SKILL.md ok completed", "skills/get skill://gw/beta/SKILL.md denied not_granted", "skills/get skill://gw/alpha/none.md denied not_found", "skills/get  denied invalid_uri", "resources/read skill://gw/alpha/docs/guide.md ok completed"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
}

// The second MCP server behind /mcp/oauth serves the same skills by mapped identity.
func TestSkillsOverAccessOAuth(t *testing.T) {
	f := newSkillFixture(t)
	verifier, token := accessFixture(t, map[string]string{"alice@example.net": "other"})
	h, e := (&Gateway{Path: f.path, PublicOrigin: "https://mcp.example.org", AccessOAuth: verifier, Skills: f.source}).Handler()
	if e != nil {
		t.Fatal(e)
	}
	post := func(method, uri string) string {
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": map[string]any{"uri": uri}})
		r := httptest.NewRequest("POST", "http://mcp.example.org/mcp/oauth", bytes.NewReader(body))
		r.Header.Set("Cf-Access-Jwt-Assertion", token("alice@example.net"))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("MCP-Protocol-Version", legacy)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Body.String()
	}
	if b := post("skills/list", ""); !strings.Contains(b, "gw/beta/") || strings.Contains(b, "alpha") {
		t.Fatal(b)
	}
	for _, method := range []string{"skills/get", "resources/read"} {
		if b := post(method, "skill://gw/beta/SKILL.md"); strings.Contains(b, `"error"`) || !strings.Contains(b, "beta") {
			t.Fatal(method, b)
		}
		if b := post(method, "skill://gw/alpha/SKILL.md"); !strings.Contains(b, "-32602") {
			t.Fatal(method, b)
		}
	}
}

func TestSkillsDisabledIsUnchanged(t *testing.T) {
	f := newSkillFixture(t)
	off, e := (&Gateway{Path: f.path, Timeout: time.Second}).Handler()
	if e != nil {
		t.Fatal(e)
	}
	discovered, _ := rpc(t, off, modern, clientToken, "server/discover", nil)
	if want := map[string]any{"logging": map[string]any{}, "tools": map[string]any{"listChanged": true}}; !reflect.DeepEqual(discovered["capabilities"], want) {
		t.Fatal(discovered["capabilities"])
	}
	for _, version := range []string{modern, legacy} {
		for _, method := range []string{"skills/list", "skills/get"} {
			// The SDK refuses unknown methods before JSON-RPC dispatch.
			if w := send(off, version, clientToken, method, map[string]any{"uri": "skill://gw/alpha/SKILL.md"}); w.Code != 400 && !strings.Contains(w.Body.String(), "-32601") {
				t.Fatal(version, method, w.Code, w.Body)
			}
		}
		if _, failed := rpc(t, off, version, clientToken, "resources/read", map[string]any{"uri": "skill://gw/alpha/SKILL.md"}); failed["code"] != -32602.0 {
			t.Fatal(version, failed)
		}
		on, _ := rpc(t, f.handler, version, clientToken, "tools/list", nil)
		was, _ := rpc(t, off, version, clientToken, "tools/list", nil)
		if !reflect.DeepEqual(on, was) {
			t.Fatal("tools changed")
		}
	}
}
