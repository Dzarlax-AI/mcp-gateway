package admin

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mcp-gateway/internal/audit"
	"mcp-gateway/internal/config"
)

// F13: a failed tool-management save must leave the snapshot the handler was given untouched.
func TestToolManagementFailuresDoNotMutateSnapshot(t *testing.T) {
	ctx := context.Background()
	mutateWrongURL := func(c *config.Config) {
		server := c.Servers["test"]
		server.URL = "https://not-allowed.example/mcp"
		c.Servers["test"] = server
	}
	for _, tc := range []struct {
		name     string
		mutate   func(*config.Config)
		stale    bool
		wantCode int
	}{
		{name: "validation error", mutate: mutateWrongURL, wantCode: 400},
		{name: "cas conflict", stale: true, wantCode: 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, s, _ := managementFixture(t)
			_, csrf := login(t, h)
			snap, err := s.ReadSnapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			original, err := s.ReadSnapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if tc.mutate != nil {
				tc.mutate(snap.Config)
				tc.mutate(original.Config)
			}
			if tc.stale {
				// Another writer commits first, so the handler's snapshot is stale.
				bumped := clone(original.Config)
				server := bumped.Servers["test"]
				server.Description = "changed elsewhere"
				bumped.Servers["test"] = server
				if _, err = s.CompareAndSwap(ctx, original.Revision, bumped, nil); err != nil {
					t.Fatal(err)
				}
			}
			form := url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "tool": {"read_a"}, "operation_kind": {"write"}}
			r := httptest.NewRequest("POST", "http://127.0.0.1:8081/admin/servers/test/tool-operation", strings.NewReader(form.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			if !h.toolManagement(w, r, snap, csrf, "tester") {
				t.Fatal("route not handled")
			}
			if w.Code != tc.wantCode {
				t.Fatal(w.Code, w.Body.String())
			}
			if !reflect.DeepEqual(snap.Config, original.Config) || snap.Revision != original.Revision {
				t.Fatal("snapshot passed to failed save was mutated")
			}
			if !strings.Contains(w.Body.String(), "No changes were saved") && !strings.Contains(w.Body.String(), "Registry changed") {
				t.Fatal("failure page does not explain the rejected save")
			}
		})
	}
}

// F14: revealing a client key writes exactly one audit event without key material.
func TestClientKeyRevealIsAuditedWithoutSecret(t *testing.T) {
	ctx := context.Background()
	h, s := adminFixture(t)
	dir := filepath.Join(t.TempDir(), "audit")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	sink, err := audit.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.audit = sink
	cookie, csrf := login(t, h)
	post := func(path string, form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "http://127.0.0.1:8081"+path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://127.0.0.1:8081")
		r.Header.Set("Accept", "application/json")
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	snap, _ := s.ReadSnapshot(ctx)
	if w := post("/admin/connection/keys/create", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "name": {"Laptop"}}); w.Code != 200 {
		t.Fatal("create", w.Code, w.Body.String())
	}
	snap, _ = s.ReadSnapshot(ctx)
	id := ""
	for pid, p := range snap.Config.Principals {
		if p.TokenHash != "" {
			id = pid
		}
	}
	if id == "" {
		t.Fatal("managed key not created")
	}
	w := post("/admin/connection/keys/"+id+"/reveal", url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}})
	if w.Code != 200 {
		t.Fatal("reveal", w.Code, w.Body.String())
	}
	var shown struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &shown); err != nil || !strings.HasPrefix(shown.Token, "mgw_") {
		t.Fatal("reveal response")
	}

	files, _ := filepath.Glob(filepath.Join(dir, "audit-*.jsonl"))
	var reveals []map[string]any
	var raw strings.Builder
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			line := scanner.Text()
			raw.WriteString(line)
			var event map[string]any
			if json.Unmarshal([]byte(line), &event) == nil && event["kind"] == "client_key_reveal" {
				reveals = append(reveals, event)
			}
		}
		f.Close()
	}
	if len(reveals) != 1 {
		t.Fatalf("expected exactly one client_key_reveal event, got %d", len(reveals))
	}
	if reveals[0]["target"] != id || reveals[0]["outcome"] != "revealed" || reveals[0]["actor"] == "" {
		t.Fatal("unexpected reveal event", reveals[0])
	}
	if strings.Contains(raw.String(), shown.Token) || strings.Contains(raw.String(), "mgw_") || strings.Contains(raw.String(), shown.Token[:12]) {
		t.Fatal("audit output contains key material")
	}
}

// F14: a stale revision on a reveal is audited as a failed reveal, not as a registry conflict.
func TestClientKeyRevealStaleRevisionIsAudited(t *testing.T) {
	ctx := context.Background()
	h, s := adminFixture(t)
	dir := filepath.Join(t.TempDir(), "audit")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	sink, err := audit.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	h.audit = sink
	cookie, csrf := login(t, h)
	snap, _ := s.ReadSnapshot(ctx)
	r := httptest.NewRequest("POST", "http://127.0.0.1:8081/admin/connection/keys/create", strings.NewReader(url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "name": {"Laptop"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://127.0.0.1:8081")
	r.AddCookie(cookie)
	created := httptest.NewRecorder()
	h.ServeHTTP(created, r)
	if created.Code != 200 {
		t.Fatal("create", created.Code)
	}
	snap, _ = s.ReadSnapshot(ctx)
	id := ""
	for pid, p := range snap.Config.Principals {
		if p.TokenHash != "" {
			id = pid
		}
	}
	r = httptest.NewRequest("POST", "http://127.0.0.1:8081/admin/connection/keys/"+id+"/reveal", strings.NewReader(url.Values{"csrf": {csrf}, "revision": {"0"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://127.0.0.1:8081")
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 409 || strings.Contains(w.Body.String(), "mgw_") {
		t.Fatal("stale reveal", w.Code)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "audit-*.jsonl"))
	var failed, registry int
	for _, name := range files {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			var event map[string]any
			if json.Unmarshal([]byte(line), &event) != nil {
				continue
			}
			if event["kind"] == "client_key_reveal" && event["target"] == id && event["outcome"] == "failed" {
				failed++
			}
			if event["kind"] == "client_key_change" {
				registry++
			}
		}
	}
	if failed != 1 || registry != 0 {
		t.Fatalf("stale reveal audit: failed=%d client_key_change=%d", failed, registry)
	}
}

// F15: only successful logins return their reserved slot. Failed attempts keep it.
func TestLoginBudgetCountsOnlyFailures(t *testing.T) {
	h, _ := adminFixture(t)
	peer := "192.0.2.1:1234"
	for i := 0; i < 8; i++ {
		login(t, h)
	}
	window, ok := h.a.reserveLogin(peer)
	if !ok {
		t.Fatal("successful logins consumed the quota")
	}
	h.a.refundLogin(peer, window)
	for i := 0; i < 5; i++ {
		if !reserved(h.a, peer) {
			t.Fatal("refused before the failure budget was used")
		}
	}
	if reserved(h.a, peer) {
		t.Fatal("sixth attempt after five failures was allowed")
	}
	// HTTP path: the refused attempt is 429 even with the correct token.
	nonce := loginNonce(t, h)
	w := request(h, "POST", "/admin/login", url.Values{"csrf": {nonce.Value}, "token": {adminToken}}, nonce)
	if w.Code != 429 {
		t.Fatal("expected 429 after budget exhausted", w.Code)
	}
}

// F15: parallel attempts from one peer cannot exceed the budget.
func TestLoginBudgetHoldsUnderParallelAttempts(t *testing.T) {
	h, _ := adminFixture(t)
	var wg sync.WaitGroup
	var granted atomic.Int64
	start := make(chan struct{})
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func(port int) {
			defer wg.Done()
			<-start
			if reserved(h.a, fmt.Sprintf("192.0.2.77:%d", port)) {
				granted.Add(1)
			}
		}(40000 + i)
	}
	close(start)
	wg.Wait()
	if granted.Load() != maxLoginFailures {
		t.Fatalf("parallel reservations granted %d, want %d", granted.Load(), maxLoginFailures)
	}
}

func TestLoginBudgetEvictsOldestPeer(t *testing.T) {
	h, _ := adminFixture(t)
	peerAt := func(i int) string { return fmt.Sprintf("10.1.%d.%d:1", i/256, i%256) }
	for i := 0; i < maxLoginPeers; i++ {
		reserved(h.a, peerAt(i))
	}
	fresh := "10.9.9.9:1"
	if !reserved(h.a, fresh) {
		t.Fatal("new peer refused on a full table")
	}
	h.a.mu.Lock()
	size := len(h.a.attempts)
	_, oldestKept := h.a.attempts[loginPeer(peerAt(0))]
	_, secondKept := h.a.attempts[loginPeer(peerAt(1))]
	_, freshKept := h.a.attempts[loginPeer(fresh)]
	h.a.mu.Unlock()
	if size != maxLoginPeers || oldestKept || !secondKept || !freshKept {
		t.Fatal("overflow did not evict the oldest entry", size, oldestKept, secondKept, freshKept)
	}
}

func loginNonce(t *testing.T, h *handler) *http.Cookie {
	t.Helper()
	w := request(h, "GET", "/admin/login", nil)
	for _, c := range w.Result().Cookies() {
		if c.Name == "gateway_login_csrf" {
			return c
		}
	}
	t.Fatal("missing login csrf")
	return nil
}

// reserved reports whether a login slot could be reserved, discarding the window.
func reserved(a *auth, peer string) bool {
	_, ok := a.reserveLogin(peer)
	return ok
}

// A refund from a reservation whose window expired must not reduce the
// replacement window's failure count.
func TestLateRefundDoesNotReduceReplacementWindow(t *testing.T) {
	h, _ := adminFixture(t)
	peer := "192.0.2.9:1"
	stale, ok := h.a.reserveLogin(peer)
	if !ok {
		t.Fatal("first reservation refused")
	}
	// Expire the original window, as for a login that stalled past it.
	h.a.mu.Lock()
	v := h.a.attempts[loginPeer(peer)]
	v.until = time.Now().Add(-time.Second)
	h.a.attempts[loginPeer(peer)] = v
	h.a.mu.Unlock()
	for i := 0; i < maxLoginFailures; i++ {
		if !reserved(h.a, peer) {
			t.Fatal("replacement window refused early")
		}
	}
	h.a.refundLogin(peer, stale)
	if reserved(h.a, peer) {
		t.Fatal("late refund reopened the replacement window")
	}
}
