package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcp-gateway/internal/config"
)

// slowUpstream serves a stateful synthetic MCP server and delays selected
// requests, emulating a slow network path to the upstream.
func slowUpstream(t *testing.T, delayDelete, delayList time.Duration) (string, <-chan struct{}) {
	return syntheticUpstream(t, delayDelete, delayList, false)
}

func syntheticUpstream(t *testing.T, delayDelete, delayList time.Duration, failList bool) (string, <-chan struct{}) {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "synthetic", Version: "1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "echo", Description: "echo text"}, func(context.Context, *mcp.CallToolRequest, struct {
		Text string `json:"text"`
	}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{}, nil, nil
	})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	deleted := make(chan struct{}, 4)
	back := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			time.Sleep(delayDelete)
			deleted <- struct{}{}
		} else if r.Method == http.MethodPost {
			b, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(b))
			var msg struct {
				Method string
				ID     json.RawMessage
			}
			_ = json.Unmarshal(b, &msg)
			if msg.Method == "tools/list" {
				time.Sleep(delayList)
				if failList {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":` + string(msg.ID) + `,"error":{"code":-32603,"message":"synthetic failure"}}`))
					return
				}
			}
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(back.Close)
	return back.URL + "/mcp", deleted
}

func TestSlowSessionCloseDoesNotDiscardFetchedCatalog(t *testing.T) {
	url, deleted := slowUpstream(t, 1500*time.Millisecond, 0)
	p := newProvider(options{refreshTimeout: 700 * time.Millisecond})
	defer p.Close()
	c := Connection{ID: "slow", Revision: 1, Server: config.Server{URL: url, Tools: map[string]config.Tool{}}}
	start := time.Now()
	tools, err := p.Get(context.Background(), c, false)
	if err != nil {
		t.Fatalf("fetched catalog discarded because of slow close: %v", err)
	}
	if len(tools) != 1 || tools[0].Name != "echo" {
		t.Fatalf("unexpected tools: %+v", tools)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("catalog waited for session close: %v", elapsed)
	}
	select {
	case <-deleted:
	case <-time.After(sessionCloseGrace + time.Second):
		t.Fatal("session close was not delivered after the fetch completed")
	}
}

func TestSlowToolListStillHitsRefreshDeadline(t *testing.T) {
	url, _ := slowUpstream(t, 0, 2*time.Second)
	p := newProvider(options{refreshTimeout: 300 * time.Millisecond})
	defer p.Close()
	c := Connection{ID: "slowlist", Revision: 1, Server: config.Server{URL: url, Tools: map[string]config.Tool{}}}
	start := time.Now()
	if _, err := p.Get(context.Background(), c, false); !errors.Is(err, ErrCatalog) {
		t.Fatalf("slow tools/list escaped the refresh deadline: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("refresh deadline not enforced: %v", elapsed)
	}
}

func TestEarlyFetchErrorStillReleasesSession(t *testing.T) {
	url, deleted := syntheticUpstream(t, 0, 0, true)
	p := newProvider(options{refreshTimeout: 2 * time.Second})
	defer p.Close()
	c := Connection{ID: "failing", Revision: 1, Server: config.Server{URL: url, Tools: map[string]config.Tool{}}}
	if _, err := p.Get(context.Background(), c, false); !errors.Is(err, ErrCatalog) {
		t.Fatalf("failed tools/list must be ErrCatalog: %v", err)
	}
	select {
	case <-deleted:
	case <-time.After(sessionCloseGrace + time.Second):
		t.Fatal("session was not released after an early fetch error")
	}
}
