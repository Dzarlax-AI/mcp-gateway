package admin

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mcp-gateway/internal/config"
	"mcp-gateway/internal/upstream"
)

// noticeEnv wraps nodeEnv with an awaitable background refresh.
type noticeEnv struct {
	*nodeEnv
	done chan struct{}
}

func newNoticeEnv(t *testing.T) *noticeEnv {
	e := &noticeEnv{nodeEnv: newNodeEnv(t), done: make(chan struct{}, 8)}
	e.h.nodeRefreshHook = func() { e.done <- struct{}{} }
	return e
}

func (e *noticeEnv) get(path string) string {
	e.t.Helper()
	w := request(e.h, "GET", path, nil, e.cookie)
	if w.Code != 200 {
		e.t.Fatal(path, w.Code)
	}
	return w.Body.String()
}

func (e *noticeEnv) wait() {
	e.t.Helper()
	select {
	case <-e.done:
	case <-time.After(5 * time.Second):
		e.t.Fatal("refresh did not finish")
	}
}

// page loads the servers page, waits for a refresh if one was started, and loads it again.
func (e *noticeEnv) page() string {
	e.t.Helper()
	e.get("/admin/servers")
	select {
	case <-e.done:
	case <-time.After(300 * time.Millisecond):
	}
	return e.get("/admin/servers")
}

func (h *handler) refreshing() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.nodeRefreshing
}

func (e *noticeEnv) idle(path string) {
	e.t.Helper()
	e.get(path)
	select {
	case <-e.done:
		e.t.Fatal("unexpected refresh")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestNodeNoticeNoNodesNoFetch(t *testing.T) {
	e := newNoticeEnv(t)
	body := e.get("/admin/servers")
	e.idle("/admin/servers")
	if len(e.calls) != 0 || strings.Contains(body, "data-node-notice") {
		t.Fatal("fetched or banner without nodes")
	}
}

func TestNodeNoticeNewServerBanner(t *testing.T) {
	e := newNoticeEnv(t)
	e.mustApply(nil)
	e.calls = nil
	e.manifest.Servers = append(e.manifest.Servers, upstream.NodeManifestServer{Name: "extra", Description: "X", Tools: []string{"t"}})
	body := e.page()
	if !strings.Contains(body, "1 new server") || !strings.Contains(body, "Review import") {
		t.Fatal(body)
	}
	link := "/admin/nodes/import?host=" + url.QueryEscape(nodeHost) + "&amp;route=tailnet&amp;pin=" + nodePin
	if !strings.Contains(body, link) {
		t.Fatal("link missing", link, body)
	}
	if strings.Contains(body, nodeToken) || len(e.calls) != 1 || e.calls[0] != nodeToken {
		t.Fatal("token handling", e.calls)
	}
	if len(e.snap().Config.Servers) != 2 {
		t.Fatal("registry written")
	}
}

func TestNodeNoticeWorkspaceBanner(t *testing.T) {
	e := newNoticeEnv(t)
	e.h.batchClassified = true
	e.mustApply(nil)
	e.manifest.Servers[0].Description = "Changed"
	body := e.page()
	if !strings.Contains(body, "1 changed server") || !strings.Contains(body, "data-node-notice") {
		t.Fatal(body)
	}
}

func TestNodeNoticeUnchangedManifestNoBanner(t *testing.T) {
	e := newNoticeEnv(t)
	e.mustApply(nil)
	e.calls = nil
	if body := e.page(); strings.Contains(body, "data-node-notice") || len(e.calls) != 1 {
		t.Fatal("banner or fetch count", len(e.calls))
	}
}

func TestNodeNoticeRemovedAloneNoBanner(t *testing.T) {
	e := newNoticeEnv(t)
	e.mustApply(nil)
	e.manifest.Servers = e.manifest.Servers[:1]
	e.calls = nil
	if body := e.page(); strings.Contains(body, "data-node-notice") || len(e.calls) != 1 {
		t.Fatal("banner for removal only, or no fetch", len(e.calls))
	}
}

func TestNodeNoticeInconsistentRecordsNeverSendStoredToken(t *testing.T) {
	e := newNoticeEnv(t)
	e.mustApply(nil)
	snap := e.snap()
	s := snap.Config.Servers["mac.notes"]
	s.TLSServerSPKISHA256 = nodePin2
	snap.Config.Servers["mac.notes"] = s
	if _, err := e.s.CompareAndSwap(context.Background(), snap.Revision, snap.Config, nil); err != nil {
		t.Fatal(err)
	}
	e.calls = nil
	body := e.get("/admin/servers")
	select {
	case <-e.done:
		t.Fatal("refresh started")
	case <-time.After(50 * time.Millisecond):
	}
	if len(e.calls) != 0 || strings.Contains(body, "data-node-notice") {
		t.Fatal("contacted node", e.calls)
	}
}

func TestNodeNoticeFailureIsGeneric(t *testing.T) {
	e := newNoticeEnv(t)
	e.mustApply(nil)
	e.fetchErr = upstream.ErrManifestUnauthorized
	body := e.page()
	if !strings.Contains(body, "Could not read the manifest of node mac") || strings.Contains(body, "rejected the token") || strings.Contains(body, nodeToken) {
		t.Fatal(body)
	}
}

func TestNodeNoticeCacheAndRevision(t *testing.T) {
	e := newNoticeEnv(t)
	e.mustApply(nil)
	e.calls = nil
	e.page()
	e.idle("/admin/servers")
	if len(e.calls) != 1 {
		t.Fatal("cache not used", len(e.calls))
	}
	// A change to this node's records triggers a refresh.
	snap := e.snap()
	s := snap.Config.Servers["mac.notes"]
	s.Description = "Edited"
	snap.Config.Servers["mac.notes"] = s
	if _, err := e.s.CompareAndSwap(context.Background(), snap.Revision, snap.Config, nil); err != nil {
		t.Fatal(err)
	}
	e.get("/admin/servers")
	e.wait()
	if len(e.calls) != 2 {
		t.Fatal("no refresh after revision change", len(e.calls))
	}
	// Staleness by age.
	e.h.mu.Lock()
	for k, c := range e.h.nodeChecks {
		c.at = time.Now().Add(-6 * time.Minute)
		e.h.nodeChecks[k] = c
	}
	e.h.mu.Unlock()
	e.get("/admin/servers")
	e.wait()
	if len(e.calls) != 3 {
		t.Fatal("no refresh after expiry", len(e.calls))
	}
}

func TestNodeNoticeSingleflightAndImportSkip(t *testing.T) {
	e := newNoticeEnv(t)
	e.mustApply(nil)
	var n int32
	release := make(chan struct{})
	e.h.nodeFetchHook = func(context.Context, string, string, string, string) (upstream.NodeManifest, error) {
		atomic.AddInt32(&n, 1)
		<-release
		return e.manifest, nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); e.get("/admin/servers") }()
	}
	wg.Wait()
	close(release)
	e.wait()
	if atomic.LoadInt32(&n) != 1 {
		t.Fatal("fetches", n)
	}
	// While an import runs, no refresh starts.
	e.h.mu.Lock()
	e.h.nodeChecks = nil
	e.h.mu.Unlock()
	e.h.mu.Lock()
	e.h.nodeImporting = true
	e.h.mu.Unlock()
	e.idle("/admin/servers")
	if atomic.LoadInt32(&n) != 1 {
		t.Fatal("refresh during import")
	}
}

func TestNodeImportPrefill(t *testing.T) {
	e := newNoticeEnv(t)
	q := url.Values{"host": {nodeHost}, "route": {"tailnet"}, "pin": {nodePin}}
	body := e.get("/admin/nodes/import?" + q.Encode())
	if !strings.Contains(body, `value="`+nodeHost+`"`) || !strings.Contains(body, `value="`+nodePin+`"`) || !strings.Contains(body, `value="tailnet" selected`) {
		t.Fatal("not prefilled")
	}
	for name, bad := range map[string]url.Values{
		"host":  {"host": {"Bad Host"}, "route": {"tailnet"}, "pin": {nodePin}},
		"route": {"host": {nodeHost}, "route": {"nope"}, "pin": {nodePin}},
		"pin":   {"host": {nodeHost}, "route": {"tailnet"}, "pin": {"zz"}},
	} {
		b := e.get("/admin/nodes/import?" + bad.Encode())
		if strings.Contains(b, nodeHost) || strings.Contains(b, nodePin) {
			t.Fatal("invalid prefill accepted", name)
		}
	}
	e.mustApply(nil)
	if strings.Contains(e.get("/admin/nodes/import?"+q.Encode()), nodeToken) {
		t.Fatal("token rendered")
	}
}

func (e *noticeEnv) edit(f func(c *config.Config)) {
	e.t.Helper()
	snap := e.snap()
	f(snap.Config)
	if _, err := e.s.CompareAndSwap(context.Background(), snap.Revision, snap.Config, nil); err != nil {
		e.t.Fatal(err)
	}
}

func TestNodeNoticeUnrelatedEditKeepsCacheAndBanner(t *testing.T) {
	e := newNoticeEnv(t)
	e.mustApply(nil)
	e.manifest.Servers = append(e.manifest.Servers, upstream.NodeManifestServer{Name: "extra", Tools: []string{"t"}})
	e.calls = nil
	e.page()
	e.edit(func(c *config.Config) {
		c.Servers["manual"] = config.Server{Description: "m", URL: "https://manual.example.test/mcp", Tools: map[string]config.Tool{}}
		c.HTTPSAllowlist = append(c.HTTPSAllowlist, "https://manual.example.test/mcp")
	})
	body := e.get("/admin/servers")
	select {
	case <-e.done:
		t.Fatal("refetch after unrelated edit")
	case <-time.After(50 * time.Millisecond):
	}
	if len(e.calls) != 1 || !strings.Contains(body, "1 new server") {
		t.Fatal("cache lost", len(e.calls))
	}
}

func TestNodeNoticeRegistryChangeDuringRefreshSkipsHost(t *testing.T) {
	e := newNoticeEnv(t)
	e.mustApply(nil)
	e.calls = nil
	entered, release := make(chan struct{}), make(chan struct{})
	e.h.nodeRefreshStart = func() { close(entered); <-release }
	e.get("/admin/servers")
	<-entered
	e.edit(func(c *config.Config) {
		for id, s := range c.Servers {
			s.TLSServerSPKISHA256 = nodePin2
			c.Servers[id] = s
		}
	})
	close(release)
	e.wait()
	if len(e.calls) != 0 {
		t.Fatal("old identity contacted", e.calls)
	}
}

func TestNodeNoticeImportCancelsRefresh(t *testing.T) {
	e := newNoticeEnv(t)
	e.mustApply(nil)
	var mu sync.Mutex
	n := 0
	started, cancelled := make(chan struct{}), make(chan struct{})
	e.h.nodeFetchHook = func(ctx context.Context, _, _, _, _ string) (upstream.NodeManifest, error) {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if first {
			close(started)
			<-ctx.Done()
			close(cancelled)
			return upstream.NodeManifest{}, ctx.Err()
		}
		return e.manifest, nil
	}
	e.get("/admin/servers")
	<-started
	if code, body := e.post("preview", nil); code != 200 {
		t.Fatal("import blocked by refresh", code, body)
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh not cancelled")
	}
	e.wait()
	if strings.Contains(e.get("/admin/servers"), "Could not read") {
		t.Fatal("aborted refresh cached as failure")
	}
}

func TestNodeNoticeRouteMismatchNeverSendsStoredToken(t *testing.T) {
	e := newNoticeEnv(t)
	e.mustApply(nil)
	e.edit(func(c *config.Config) {
		s := c.Servers["mac.notes"]
		s.InternalRoute = "other"
		c.Servers["mac.notes"] = s
	})
	e.calls = nil
	e.idle("/admin/servers")
	if len(e.calls) != 0 {
		t.Fatal("contacted node", e.calls)
	}
}

func TestNodeNoticeBasePathAndFailureHasNoLink(t *testing.T) {
	e := newNoticeEnv(t)
	e.h.a.basePath = "/gateway"
	e.mustApply(nil)
	e.manifest.Servers = append(e.manifest.Servers, upstream.NodeManifestServer{Name: "extra", Tools: []string{"t"}})
	body := e.page()
	if !strings.Contains(body, `href="/gateway/admin/nodes/import?host=`) {
		t.Fatal("base path missing")
	}
	e.h.mu.Lock()
	e.h.nodeChecks = nil
	e.h.mu.Unlock()
	e.fetchErr = upstream.ErrManifestUnavailable
	body = e.page()
	if !strings.Contains(body, "checked just now") || strings.Contains(body, "nodes/import?host=") {
		t.Fatal(body)
	}
}

func TestNodeNoticeConflictAloneShowsBanner(t *testing.T) {
	e := newNoticeEnv(t)
	e.mustApply(nil)
	e.edit(func(c *config.Config) {
		s := c.Servers["mac.notes"]
		s.AuthHeader = "X-Key"
		c.Servers["mac.notes"] = s
	})
	e.idle("/admin/servers") // custom credential: host not checkable, no banner
	e.edit(func(c *config.Config) {
		s := c.Servers["mac.notes"]
		s.AuthHeader = ""
		c.Servers["mac.notes"] = s
		c.Servers["mac.extra"] = config.Server{Description: "m", URL: "https://manual.example.test/mcp", Tools: map[string]config.Tool{}}
		c.HTTPSAllowlist = append(c.HTTPSAllowlist, "https://manual.example.test/mcp")
	})
	e.manifest.Servers = append(e.manifest.Servers, upstream.NodeManifestServer{Name: "extra", Tools: []string{"t"}})
	if body := e.page(); !strings.Contains(body, "1 conflicting server") {
		t.Fatal(body)
	}
}

func TestNodeNoticeHostCap(t *testing.T) {
	e := newNoticeEnv(t)
	secrets := map[string]*string{}
	snap := e.snap()
	for i := 0; i < 17; i++ {
		host := fmt.Sprintf("n%02d.tailnet.test", i)
		id := fmt.Sprintf("n%02d.s", i)
		u := nodeServerURL(host, "s")
		snap.Config.Servers[id] = config.Server{Description: "d", URL: u, Tools: map[string]config.Tool{}, TokenRef: id,
			InternalRoute: "tailnet", TLSServerSPKISHA256: nodePin, TLSClientAuth: true}
		snap.Config.HTTPSAllowlist = append(snap.Config.HTTPSAllowlist, u)
		tok := nodeToken
		secrets[id] = &tok
	}
	if _, err := e.s.CompareAndSwap(context.Background(), snap.Revision, snap.Config, secrets); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	hosts := map[string]bool{}
	e.h.nodeFetchHook = func(_ context.Context, host, _, _, _ string) (upstream.NodeManifest, error) {
		mu.Lock()
		hosts[host] = true
		mu.Unlock()
		return upstream.NodeManifest{Node: "x"}, nil
	}
	e.get("/admin/servers")
	e.wait()
	if len(hosts) != 16 {
		t.Fatal("hosts fetched", len(hosts))
	}
}

func TestNodeNoticeRefetchesOnlyStaleNodes(t *testing.T) {
	e := newNoticeEnv(t)
	secrets := map[string]*string{}
	snap := e.snap()
	for _, n := range []string{"a", "b"} {
		host, id := n+".tailnet.test", n+".s"
		u := nodeServerURL(host, "s")
		snap.Config.Servers[id] = config.Server{Description: "d", URL: u, Tools: map[string]config.Tool{}, TokenRef: id,
			InternalRoute: "tailnet", TLSServerSPKISHA256: nodePin, TLSClientAuth: true}
		snap.Config.HTTPSAllowlist = append(snap.Config.HTTPSAllowlist, u)
		tok := nodeToken
		secrets[id] = &tok
	}
	if _, err := e.s.CompareAndSwap(context.Background(), snap.Revision, snap.Config, secrets); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var fetched []string
	e.h.nodeFetchHook = func(_ context.Context, host, _, _, _ string) (upstream.NodeManifest, error) {
		mu.Lock()
		fetched = append(fetched, host)
		mu.Unlock()
		return upstream.NodeManifest{Node: "x"}, nil
	}
	e.get("/admin/servers")
	e.wait()
	if len(fetched) != 2 {
		t.Fatal("first refresh", fetched)
	}
	e.edit(func(c *config.Config) {
		s := c.Servers["a.s"]
		s.Description = "edited"
		c.Servers["a.s"] = s
	})
	e.get("/admin/servers")
	e.wait()
	if len(fetched) != 3 || fetched[2] != "a.tailnet.test" {
		t.Fatal("only the changed node may be refetched", fetched)
	}
}
