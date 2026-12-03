package admin

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp-gateway/internal/config"
	"mcp-gateway/internal/store"
	"mcp-gateway/internal/upstream"
)

const (
	nodeHost   = "mac.tailnet.test"
	nodeToken  = "synthetic-node-token-0123456789"
	nodeToken2 = "synthetic-node-token-replaced-99"
)

var (
	nodePin  = strings.Repeat("ab", 32)
	nodePin2 = strings.Repeat("cd", 32)
)

type nodeEnv struct {
	t        *testing.T
	h        *handler
	s        store.Store
	cookie   *http.Cookie
	csrf     string
	manifest upstream.NodeManifest
	calls    []string // tokens seen by the manifest request
	fetchErr error
}

func newNodeEnv(t *testing.T) *nodeEnv {
	t.Helper()
	t.Setenv("ADMIN_TEST_AGENT", "synthetic-agent-key-0123456789")
	setRoutes(t, "tailnet=100.64.0.7:443,other=100.64.0.8:443")
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	path := filepath.Join(t.TempDir(), "client.key")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := upstream.ConfigureClientKeyFile(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upstream.ConfigureClientKeyFile("") })
	h, s := adminFixture(t)
	e := &nodeEnv{t: t, h: h, s: s}
	e.cookie, e.csrf = login(t, h)
	e.manifest = upstream.NodeManifest{Node: "mac", Version: 1, Servers: []upstream.NodeManifestServer{
		{Name: "filesystem", Description: "Files", Tools: []string{"read_file", "write_file"}},
		{Name: "notes", Description: "Notes", Tools: []string{"search"}},
	}}
	h.nodeFetchHook = func(_ context.Context, host, route, pin, token string) (upstream.NodeManifest, error) {
		e.calls = append(e.calls, token)
		return e.manifest, e.fetchErr
	}
	return e
}

func (e *nodeEnv) snap() store.Snapshot {
	e.t.Helper()
	snap, err := e.s.ReadSnapshot(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return snap
}

func (e *nodeEnv) post(action string, extra map[string]string) (int, string) {
	e.t.Helper()
	snap := e.snap()
	f := url.Values{"csrf": {e.csrf}, "revision": {fmt.Sprint(snap.Revision)}, "host": {nodeHost}, "internal_route": {"tailnet"}, "pin": {nodePin}, "token": {nodeToken}}
	for k, v := range extra {
		if v == "-" {
			f.Del(k)
		} else {
			f.Set(k, v)
		}
	}
	w := request(e.h, "POST", "/admin/nodes/import/"+action, f, e.cookie)
	return w.Code, w.Body.String()
}

// hash previews and returns the plan hash embedded in the page.
func (e *nodeEnv) preview(extra map[string]string) (string, string) {
	e.t.Helper()
	code, body := e.post("preview", extra)
	if code != 200 {
		e.t.Fatal("preview", code, body)
	}
	const marker = `name="plan_hash" value="`
	i := strings.Index(body, marker)
	if i < 0 {
		e.t.Fatal("no plan hash", body)
	}
	rest := body[i+len(marker):]
	return rest[:strings.Index(rest, `"`)], body
}

func (e *nodeEnv) apply(extra map[string]string) (int, string) {
	e.t.Helper()
	hash, _ := e.preview(extra)
	m := map[string]string{"plan_hash": hash}
	for k, v := range extra {
		m[k] = v
	}
	return e.post("apply", m)
}

func (e *nodeEnv) mustApply(extra map[string]string) string {
	e.t.Helper()
	code, body := e.apply(extra)
	if code != 200 {
		e.t.Fatal("apply", code, body)
	}
	return body
}

func (e *nodeEnv) secret(id string) string {
	e.t.Helper()
	v, err := e.s.ResolveSecret(context.Background(), id)
	if err != nil {
		e.t.Fatal(id, err)
	}
	return v
}

// seedEnabled enables a node server with tools, a manual approval, batch read,
// and client permissions, directly in the registry.
func (e *nodeEnv) seedEnabled(id string) {
	e.t.Helper()
	snap := e.snap()
	c := snap.Config
	s := c.Servers[id]
	s.Enabled = true
	s.BatchReadProfile, s.BatchReadEnabled, s.BatchReadEndpoint = "calendar-mcp-v1", true, s.URL
	s.Tools = map[string]config.Tool{
		"read_file":  {Enabled: true, AccessMode: "shared", OperationKind: "read", OperationContractHash: strings.Repeat("ab", 32)},
		"write_file": {AccessMode: "shared"},
	}
	c.Servers[id] = s
	p := c.Principals["codex"]
	p.Grants = map[string]map[string]config.Grant{id: {"read_file": {AllowedArguments: []string{"path"}, RequiredArguments: []string{}}}}
	c.Principals["codex"] = p
	c.Principals["agent"] = config.Principal{AccessPolicy: config.Restricted, ToolAllowlist: map[string][]string{id: {"read_file"}}, TokenEnv: "ADMIN_TEST_AGENT"}
	if _, err := e.s.CompareAndSwap(context.Background(), snap.Revision, c, nil); err != nil {
		e.t.Fatal(err)
	}
}

func TestNodeImportPageShowsClientKeyAndRoutes(t *testing.T) {
	e := newNodeEnv(t)
	body := getPage(t, e.h, "/admin/nodes/import")
	spki, ok := upstream.ClientSPKI()
	if !ok || !strings.Contains(body, spki) || !strings.Contains(body, "tailnet (100.64.0.7:443)") || !strings.Contains(body, "/admin/node-import.js") {
		t.Fatal(body)
	}
	w := request(e.h, "GET", "/admin/node-import.js", nil, e.cookie)
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
		t.Fatal(w.Code)
	}
}

func TestNodeImportImpossibleWithoutClientKey(t *testing.T) {
	e := newNodeEnv(t)
	_ = upstream.ConfigureClientKeyFile("")
	if body := getPage(t, e.h, "/admin/nodes/import"); !strings.Contains(body, "data-node-nokey") {
		t.Fatal("missing clear error")
	}
	for _, action := range []string{"preview", "apply"} {
		if code, _ := e.post(action, nil); code != 503 {
			t.Fatal(action, code)
		}
	}
	if len(e.calls) != 0 {
		t.Fatal("manifest requested without a client key")
	}
}

func TestNodeImportInputValidationNeverReachesNode(t *testing.T) {
	e := newNodeEnv(t)
	cases := map[string]map[string]string{
		"ip host":         {"host": "100.64.0.9"},
		"scheme host":     {"host": "https://mac.tailnet.test"},
		"path host":       {"host": "mac.tailnet.test/x"},
		"address route":   {"internal_route": "100.64.0.7:443"},
		"undefined route": {"internal_route": "nope"},
		"empty route":     {"internal_route": ""},
		"upper pin":       {"pin": strings.ToUpper(nodePin)},
		"short pin":       {"pin": "abcd"},
		"first no token":  {"token": ""},
		"bad token":       {"token": "short"},
		"gateway token":   {"token": adminToken},
	}
	for name, extra := range cases {
		for _, action := range []string{"preview", "apply"} {
			if code, body := e.post(action, extra); code != 400 || strings.Contains(body, nodeToken) {
				t.Fatal(name, action, code)
			}
		}
	}
	if len(e.calls) != 0 {
		t.Fatal("node contacted for invalid input")
	}
	// Missing CSRF and unauthenticated requests are rejected before anything runs.
	f := url.Values{"host": {nodeHost}}
	if w := request(e.h, "POST", "/admin/nodes/import/preview", f, e.cookie); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := request(e.h, "POST", "/admin/nodes/import/preview", f); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := request(e.h, "GET", "/admin/nodes/import", nil); w.Code != 303 {
		t.Fatal(w.Code)
	}
}

// (a) New servers are created disabled with no tools; preview writes nothing.
func TestNodeImportCreatesDisabledServersWithoutTools(t *testing.T) {
	e := newNodeEnv(t)
	before := e.snap()
	hash, body := e.preview(nil)
	if e.snap().Revision != before.Revision || len(e.snap().Config.Servers) != 0 {
		t.Fatal("preview wrote")
	}
	for _, want := range []string{"mac.filesystem", "mac.notes", `https://mac.tailnet.test/mcp/filesystem`, "none are enabled by import"} {
		if !strings.Contains(body, want) {
			t.Fatal("preview lacks", want)
		}
	}
	if strings.Contains(body, nodeToken) || strings.Contains(body, nodePin2) {
		t.Fatal("secret in preview")
	}
	if code, body := e.post("apply", map[string]string{"plan_hash": hash}); code != 200 {
		t.Fatal(code, body)
	}
	snap := e.snap()
	if snap.Revision != before.Revision+1 {
		t.Fatal("not exactly one CAS", snap.Revision)
	}
	for _, name := range []string{"filesystem", "notes"} {
		id := "mac." + name
		s := snap.Config.Servers[id]
		if s.Enabled || s.Tools == nil || len(s.Tools) != 0 || s.URL != "https://"+nodeHost+"/mcp/"+name || s.InternalRoute != "tailnet" ||
			s.TLSServerSPKISHA256 != nodePin || !s.TLSClientAuth || s.TokenRef != id || s.AuthHeader != "" || s.TokenEnv != "" {
			t.Fatalf("%s: %+v", id, s)
		}
		if e.secret(id) != nodeToken || !snap.Config.AllowsEndpoint(s.URL) {
			t.Fatal(id, "credential or allowlist")
		}
	}
	if snap.Config.Servers["mac.filesystem"].Description != "Files" {
		t.Fatal("description")
	}
}

// (b) Re-import with unchanged identity preserves operator state.
func TestNodeReimportUnchangedIdentityPreservesState(t *testing.T) {
	e := newNodeEnv(t)
	e.mustApply(nil)
	e.seedEnabled("mac.filesystem")
	before := e.snap()
	e.manifest.Servers[0].Description = "Files v2"
	e.calls = nil
	// No token: stored credentials are reused for the manifest request and kept.
	e.mustApply(map[string]string{"token": "-"})
	if len(e.calls) == 0 || e.calls[0] != nodeToken {
		t.Fatal("stored credential not used")
	}
	after := e.snap()
	if after.Revision != before.Revision+1 {
		t.Fatal("revision")
	}
	got, want := after.Config.Servers["mac.filesystem"], before.Config.Servers["mac.filesystem"]
	if got.Description != "Files v2" {
		t.Fatal("description not updated")
	}
	got.Description, want.Description = "", ""
	if fmt.Sprint(got) != fmt.Sprint(want) || !got.Enabled || !got.BatchReadEnabled || got.Tools["read_file"].OperationKind != "read" {
		t.Fatalf("state changed: %+v vs %+v", got, want)
	}
	if fmt.Sprint(after.Config.Principals) != fmt.Sprint(before.Config.Principals) {
		t.Fatal("principals changed")
	}
	if e.secret("mac.filesystem") != nodeToken || e.secret("mac.notes") != nodeToken {
		t.Fatal("credential changed")
	}
	// Same manifest and same token again: nothing to write.
	rev := e.snap().Revision
	if body := e.mustApply(nil); !strings.Contains(body, "Nothing to import") || e.snap().Revision != rev {
		t.Fatal("no-op import wrote")
	}
}

func TestNodeReimportNewTokenReplacesCredentialLikeConnectionPage(t *testing.T) {
	e := newNodeEnv(t)
	e.mustApply(nil)
	e.seedEnabled("mac.filesystem")
	before := e.snap()
	e.mustApply(map[string]string{"token": nodeToken2})
	after := e.snap()
	s := after.Config.Servers["mac.filesystem"]
	if e.secret("mac.filesystem") != nodeToken2 || s.Enabled || s.BatchReadEnabled || s.BatchReadEndpoint != "" || s.Tools["read_file"].OperationKind != "" || !s.Tools["read_file"].Enabled {
		t.Fatalf("%+v", s)
	}
	if len(s.Tools) != 2 || fmt.Sprint(after.Config.Principals) != fmt.Sprint(before.Config.Principals) {
		t.Fatal("tools or permissions not kept")
	}
	// The identical token again is not a replacement.
	rev := e.snap().Revision
	e.mustApply(map[string]string{"token": nodeToken2})
	if e.snap().Revision != rev {
		t.Fatal("same token rewritten")
	}
}

// (c) Identity change needs an explicit confirmation and lists what resets.
func TestNodeReimportIdentityChangeRequiresConfirmation(t *testing.T) {
	for name, extra := range map[string]map[string]string{"pin": {"pin": nodePin2}, "route": {"internal_route": "other"}} {
		t.Run(name, func(t *testing.T) {
			e := newNodeEnv(t)
			e.mustApply(nil)
			e.seedEnabled("mac.filesystem")
			before := e.snap()
			extra["token"] = nodeToken2
			_, body := e.preview(extra)
			for _, want := range []string{"identity change", "The server is disabled", "2 tool settings are removed (1 enabled, 1 with a manual", "Client permissions for this server are removed for 2 client(s)", "Batch read is turned off", "data-node-confirm"} {
				if !strings.Contains(body, want) {
					t.Fatal("preview lacks", want)
				}
			}
			// The untouched sibling is not part of the reset.
			if !strings.Contains(body, `data-node-item="mac.notes" data-action="reset"`) {
				t.Fatal("sibling should also change identity")
			}
			if code, body := e.apply(extra); code != 400 || !strings.Contains(body, "not confirmed") {
				t.Fatal("applied without confirmation", code)
			}
			if e.snap().Revision != before.Revision || !e.snap().Config.Servers["mac.filesystem"].Enabled {
				t.Fatal("unconfirmed apply wrote")
			}
			extra["confirm_identity"] = "yes"
			extra["token"] = nodeToken2 // a typed token re-keys every affected server
			e.mustApply(extra)
			after := e.snap()
			s := after.Config.Servers["mac.filesystem"]
			if after.Revision != before.Revision+1 || s.Enabled || len(s.Tools) != 0 || s.BatchReadEnabled || s.BatchReadEndpoint != "" {
				t.Fatalf("not reset: %+v", s)
			}
			if _, ok := after.Config.Principals["agent"].ToolAllowlist["mac.filesystem"]; ok || len(after.Config.Principals["codex"].Grants["mac.filesystem"]) != 0 {
				t.Fatal("permissions not cleared")
			}
			if name == "pin" && s.TLSServerSPKISHA256 != nodePin2 || name == "route" && s.InternalRoute != "other" {
				t.Fatal("identity not updated")
			}
			if e.secret("mac.filesystem") != nodeToken2 || e.secret("mac.notes") != nodeToken2 {
				t.Fatal("typed token must re-key every affected server")
			}
		})
	}
}

// (d) A name collision with anything not owned by this node host is never overwritten.
func TestNodeImportNeverOverwritesForeignRecords(t *testing.T) {
	e := newNodeEnv(t)
	snap := e.snap()
	c := snap.Config
	c.HTTPSAllowlist = []string{"https://manual.example.test/mcp", "https://other.tailnet.test/mcp/notes"}
	c.Servers["mac.filesystem"] = config.Server{URL: "https://manual.example.test/mcp", Description: "manual", Tools: map[string]config.Tool{}}
	c.Servers["mac.notes"] = config.Server{URL: "https://other.tailnet.test/mcp/notes", Description: "other node", InternalRoute: "other", TLSServerSPKISHA256: nodePin2, TLSClientAuth: true, Tools: map[string]config.Tool{}}
	if _, err := e.s.CompareAndSwap(context.Background(), snap.Revision, c, nil); err != nil {
		t.Fatal(err)
	}
	e.manifest.Servers = append(e.manifest.Servers, upstream.NodeManifestServer{Name: "calendar", Description: "Cal", Tools: []string{}})
	_, body := e.preview(nil)
	if strings.Count(body, `data-action="conflict"`) != 2 || !strings.Contains(body, `data-node-item="mac.calendar" data-action="create"`) {
		t.Fatal(body)
	}
	before := e.snap()
	e.mustApply(nil)
	after := e.snap()
	if fmt.Sprint(after.Config.Servers["mac.filesystem"]) != fmt.Sprint(before.Config.Servers["mac.filesystem"]) || fmt.Sprint(after.Config.Servers["mac.notes"]) != fmt.Sprint(before.Config.Servers["mac.notes"]) {
		t.Fatal("foreign record overwritten")
	}
	if _, ok := after.Config.Servers["mac.calendar"]; !ok || after.Revision != before.Revision+1 {
		t.Fatal("non-conflicting server not created")
	}
	// All conflicts and nothing else: no write at all.
	rev := e.snap().Revision
	e.manifest.Servers = e.manifest.Servers[:2]
	if body := e.mustApply(nil); !strings.Contains(body, "Nothing to import") || e.snap().Revision != rev {
		t.Fatal("wrote")
	}
}

func TestNodeImportDoesNotManageCustomCredentialServers(t *testing.T) {
	e := newNodeEnv(t)
	e.mustApply(nil)
	snap := e.snap()
	c := snap.Config
	s := c.Servers["mac.notes"]
	s.AuthHeader = "X-Api-Key"
	c.Servers["mac.notes"] = s
	if _, err := e.s.CompareAndSwap(context.Background(), snap.Revision, c, nil); err != nil {
		t.Fatal(err)
	}
	_, body := e.preview(map[string]string{"pin": nodePin2})
	if !strings.Contains(body, `data-node-item="mac.notes" data-action="conflict"`) {
		t.Fatal("custom auth server must be a conflict")
	}
}

// (e) Servers that disappeared from the manifest are marked and left untouched.
func TestNodeImportMarksRemovedServersOnly(t *testing.T) {
	e := newNodeEnv(t)
	e.mustApply(nil)
	e.seedEnabled("mac.filesystem")
	before := e.snap()
	e.manifest.Servers = e.manifest.Servers[1:] // filesystem disappears
	_, body := e.preview(nil)
	if !strings.Contains(body, `data-removed-id="mac.filesystem"`) || strings.Contains(body, `data-removed-id="mac.notes"`) {
		t.Fatal(body)
	}
	rev := e.snap().Revision
	e.mustApply(nil)
	after := e.snap()
	if after.Revision != rev || fmt.Sprint(after.Config.Servers["mac.filesystem"]) != fmt.Sprint(before.Config.Servers["mac.filesystem"]) || !after.Config.Servers["mac.filesystem"].Enabled {
		t.Fatal("removed server was changed")
	}
}

func TestNodeImportConflictsWriteNothing(t *testing.T) {
	e := newNodeEnv(t)
	hash, _ := e.preview(nil)
	// Registry moves after the preview: stale revision.
	stale := e.snap().Revision
	snap := e.snap()
	if _, err := e.s.CompareAndSwap(context.Background(), snap.Revision, snap.Config, nil); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.post("apply", map[string]string{"plan_hash": hash, "revision": fmt.Sprint(stale)}); code != 409 {
		t.Fatal(code)
	}
	if len(e.snap().Config.Servers) != 0 {
		t.Fatal("partial write")
	}
	// Manifest changes between preview and apply.
	hash, _ = e.preview(nil)
	e.manifest.Servers[1].Description = "changed after preview"
	rev := e.snap().Revision
	if code, _ := e.post("apply", map[string]string{"plan_hash": hash}); code != 409 || e.snap().Revision != rev || len(e.snap().Config.Servers) != 0 {
		t.Fatal(code)
	}
	// Apply without a preview hash.
	if code, _ := e.post("apply", map[string]string{"plan_hash": "-"}); code != 409 {
		t.Fatal(code)
	}
}

func TestNodeImportFetchFailuresAreGenericAndWriteNothing(t *testing.T) {
	e := newNodeEnv(t)
	for _, err := range []error{upstream.ErrManifestUnauthorized, upstream.ErrManifestForbidden, upstream.ErrManifestInvalid, upstream.ErrManifestUnavailable, upstream.ErrUpstream, fmt.Errorf("dial 100.64.0.7:443 %s", nodeToken)} {
		e.fetchErr = err
		code, body := e.post("preview", nil)
		if code != 502 || strings.Contains(body, nodeToken) || strings.Contains(body, "dial ") {
			t.Fatal(code, body)
		}
	}
	if len(e.snap().Config.Servers) != 0 {
		t.Fatal("wrote")
	}
}

// U3-1: a stored token is never sent to an unconfirmed identity.
func TestNodeStoredTokenNeverSentToDifferentIdentity(t *testing.T) {
	e := newNodeEnv(t)
	e.mustApply(nil)
	e.calls = nil
	for name, extra := range map[string]map[string]string{"pin": {"pin": nodePin2, "token": "-"}, "route": {"internal_route": "other", "token": "-"}} {
		for _, action := range []string{"preview", "apply"} {
			if code, body := e.post(action, extra); code != 400 || strings.Contains(body, nodeToken) {
				t.Fatal(name, action, code)
			}
		}
	}
	if len(e.calls) != 0 {
		t.Fatal("node contacted with a stored token", e.calls)
	}
	// Matching identity still reuses the stored token.
	e.mustApply(map[string]string{"token": "-"})
	if len(e.calls) == 0 || e.calls[0] != nodeToken {
		t.Fatal("stored token not reused for the same identity")
	}
}

// U3-5: owned servers holding different tokens require a typed token.
func TestNodeStoredTokensMustAgree(t *testing.T) {
	e := newNodeEnv(t)
	e.mustApply(nil)
	snap := e.snap()
	other := nodeToken2
	if _, err := e.s.CompareAndSwap(context.Background(), snap.Revision, snap.Config, map[string]*string{"mac.notes": &other}); err != nil {
		t.Fatal(err)
	}
	e.calls = nil
	if code, _ := e.post("preview", map[string]string{"token": "-"}); code != 400 || len(e.calls) != 0 {
		t.Fatal(code)
	}
}

// U3-7: apply cannot use a credential different from the previewed one.
func TestNodeApplyBoundToPreviewedCredential(t *testing.T) {
	e := newNodeEnv(t)
	hash, _ := e.preview(nil)
	if code, _ := e.post("apply", map[string]string{"plan_hash": hash, "token": nodeToken2}); code != 409 || len(e.snap().Config.Servers) != 0 {
		t.Fatal(code)
	}
	if strings.Contains(hash, nodeToken) {
		t.Fatal("token in plan hash")
	}
}

// U3-4: the old endpoint leaves the allowlist unless another server uses it.
func TestNodeIdentityChangeDropsUnusedOldEndpoint(t *testing.T) {
	e := newNodeEnv(t)
	e.mustApply(nil)
	snap := e.snap()
	c := snap.Config
	old := "https://" + nodeHost + "/mcp/legacy"
	c.HTTPSAllowlist = append(c.HTTPSAllowlist, old)
	s := c.Servers["mac.filesystem"]
	s.URL = old
	c.Servers["mac.filesystem"] = s
	if _, err := e.s.CompareAndSwap(context.Background(), snap.Revision, c, nil); err != nil {
		t.Fatal(err)
	}
	e.mustApply(map[string]string{"confirm_identity": "yes"})
	after := e.snap().Config
	if after.Servers["mac.filesystem"].URL == old {
		t.Fatal("url not corrected")
	}
	for _, a := range after.HTTPSAllowlist {
		if a == old {
			t.Fatal("old endpoint kept")
		}
	}
	if !after.AllowsEndpoint("https://" + nodeHost + "/mcp/filesystem") {
		t.Fatal("new endpoint missing")
	}
}

// U3-3: an apply error leaves the configuration untouched.
func TestApplyNodePlanAbortsWithoutPartialMutation(t *testing.T) {
	c := &config.Config{Servers: map[string]config.Server{}, Principals: map[string]config.Principal{}}
	plan := nodePlan{Route: "tailnet", Pin: nodePin, Items: []nodeItem{{ID: "mac.x", Action: nodeReset, identityChanged: true, URL: "http://insecure.test/x"}}}
	c.Servers["mac.x"] = config.Server{Enabled: true, URL: "https://a.test/x", Tools: map[string]config.Tool{"t": {Enabled: true}}}
	if _, _, err := applyNodePlan(c, plan, nodeToken); err == nil {
		t.Fatal("expected error")
	}
	if s := c.Servers["mac.x"]; !s.Enabled || len(s.Tools) != 1 || s.URL != "https://a.test/x" {
		t.Fatalf("partial mutation: %+v", s)
	}
}

// Hash binds the manifest content shown; ordering does not matter.
func TestNodePlanHashBindsManifestContent(t *testing.T) {
	e := newNodeEnv(t)
	e.manifest.Servers[0].Tools = []string{"a", "b"}
	e.manifest.Servers[0].ConfigHash = "h1"
	hash, _ := e.preview(nil)
	// Reordered servers and tools: same hash.
	e.manifest.Servers[0], e.manifest.Servers[1] = e.manifest.Servers[1], e.manifest.Servers[0]
	e.manifest.Servers[1].Tools = []string{"b", "a"}
	if h2, _ := e.preview(nil); h2 != hash {
		t.Fatal("ordering changed the hash")
	}
	for name, mutate := range map[string]func(){
		"tools":       func() { e.manifest.Servers[1].Tools = []string{"a", "c"} },
		"config_hash": func() { e.manifest.Servers[1].ConfigHash = "h2" },
	} {
		mutate()
		if code, _ := e.post("apply", map[string]string{"plan_hash": hash}); code != 409 || len(e.snap().Config.Servers) != 0 {
			t.Fatal(name, code)
		}
	}
}

// A URL/path reset needs a typed token even when host, route and pin match.
func TestNodeResetRequiresTypedToken(t *testing.T) {
	e := newNodeEnv(t)
	e.mustApply(nil)
	snap := e.snap()
	c := snap.Config
	old := "https://" + nodeHost + "/mcp/legacy"
	c.HTTPSAllowlist = append(c.HTTPSAllowlist, old)
	s := c.Servers["mac.filesystem"]
	s.URL = old
	c.Servers["mac.filesystem"] = s
	if _, err := e.s.CompareAndSwap(context.Background(), snap.Revision, c, nil); err != nil {
		t.Fatal(err)
	}
	rev := e.snap().Revision
	for _, action := range []string{"preview", "apply"} {
		code, body := e.post(action, map[string]string{"token": "-", "confirm_identity": "yes", "plan_hash": "x"})
		if code != 400 || !strings.Contains(body, "preview again") {
			t.Fatal(action, code)
		}
	}
	if e.snap().Revision != rev {
		t.Fatal("wrote")
	}
	// With the token typed it proceeds to the confirmation step.
	if _, body := e.preview(nil); !strings.Contains(body, "data-node-confirm") {
		t.Fatal("no confirmation offered")
	}
}
