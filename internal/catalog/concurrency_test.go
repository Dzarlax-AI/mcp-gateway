package catalog

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestPeekAndGetCloneIsolationFromCache(t *testing.T) {
	p := newProvider(options{ttl: time.Minute, load: func(context.Context, Connection) ([]*mcp.Tool, error) { return sampleTools(), nil }})
	defer p.Close()
	c := sampleConnection()
	if _, err := p.Get(context.Background(), c, false); err != nil {
		t.Fatal(err)
	}
	m, ok := p.Peek(c)
	if !ok {
		t.Fatal("peek miss")
	}
	m.Tools[0].Description = "mutated"
	m.Tools[0].InputSchema.(map[string]any)["type"] = "mutated"
	m.Tools = append(m.Tools[:0], &mcp.Tool{Name: "other"})
	m2, _ := p.Peek(c)
	got, _ := p.Get(context.Background(), c, false)
	for _, ts := range [][]*mcp.Tool{m2.Tools, got} {
		if len(ts) != 1 || ts[0].Name != "echo" || ts[0].Description != "echo text" || ts[0].InputSchema.(map[string]any)["type"] != "object" {
			t.Fatalf("cache mutated: %+v", ts)
		}
	}
}

func TestConcurrentReadsDuringRefreshAndInvalidate(t *testing.T) {
	p := newProvider(options{ttl: time.Minute, load: func(context.Context, Connection) ([]*mcp.Tool, error) { return sampleTools(), nil }})
	defer p.Close()
	c := sampleConnection()
	if _, err := p.Get(context.Background(), c, false); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if i%2 == 0 {
					if ts, err := p.Get(context.Background(), c, false); err == nil {
						ts[0].Description = "x"
					}
				} else if m, ok := p.Peek(c); ok {
					m.Tools[0].Description = "y"
				}
			}
		}(i)
	}
	for i := 0; i < 50; i++ {
		_, _ = p.Get(context.Background(), c, true)
		p.Invalidate(c.ID, int64(i+2))
		_ = p.Publish(c, int64(i+2), time.Now(), sampleTools())
	}
	close(stop)
	wg.Wait()
	if m, ok := p.Peek(Connection{ID: c.ID, Revision: 1000, Server: c.Server, Token: c.Token}); ok && m.Tools[0].Description != "echo text" {
		t.Fatalf("cache corrupted: %q", m.Tools[0].Description)
	}
}
