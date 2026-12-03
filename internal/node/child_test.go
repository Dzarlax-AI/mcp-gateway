package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The test binary doubles as the synthetic stdio MCP server: when
// NODE_TEST_CHILD is set it serves MCP on stdio instead of running tests.

func runChild() {
	if os.Getenv("NODE_TEST_HANG") != "" {
		time.Sleep(time.Minute) // never answers initialize
		return
	}
	dir := os.Getenv("NODE_TEST_DIR")
	name := os.Getenv("NODE_TEST_CHILD")
	record := func(tool string) {
		f, err := os.OpenFile(filepath.Join(dir, "calls-"+name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err == nil {
			f.WriteString(tool + "\n")
			f.Close()
		}
	}
	mark := func(s string) { os.WriteFile(filepath.Join(dir, s+"-"+name), []byte("1"), 0o600) }
	schema := map[string]any{"type": "object"}
	if os.Getenv("NODE_TEST_EXIT_AFTER_INIT") != "" {
		// Exits shortly after startup, i.e. right after initialize completed.
		go func() { time.Sleep(200 * time.Millisecond); os.Exit(0) }()
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "synthetic", Version: "1"}, nil)
	add := func(tool string, h func(ctx context.Context, args map[string]any) (*mcp.CallToolResult, error)) {
		s.AddTool(&mcp.Tool{Name: tool, Description: "synthetic " + tool, InputSchema: schema,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
			func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				record(tool)
				args := map[string]any{}
				_ = json.Unmarshal(r.Params.Arguments, &args)
				return h(ctx, args)
			})
	}
	text := func(t string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: t}}}
	}
	add("echo", func(ctx context.Context, a map[string]any) (*mcp.CallToolResult, error) {
		r := text("echo:" + a["text"].(string))
		r.StructuredContent = map[string]any{"echo": a["text"]}
		return r, nil
	})
	add("fail", func(ctx context.Context, a map[string]any) (*mcp.CallToolResult, error) {
		r := text("synthetic failure")
		r.IsError = true
		return r, nil
	})
	add("secret", func(ctx context.Context, a map[string]any) (*mcp.CallToolResult, error) { return text("secret"), nil })
	add("slow", func(ctx context.Context, a map[string]any) (*mcp.CallToolResult, error) {
		select {
		case <-ctx.Done():
			mark("cancelled")
			return nil, ctx.Err()
		case <-time.After(20 * time.Second):
			return text("slow done"), nil
		}
	})
	add("sleep", func(ctx context.Context, a map[string]any) (*mcp.CallToolResult, error) {
		ms, _ := a["ms"].(float64)
		select {
		case <-ctx.Done():
			mark("cancelled")
			return nil, ctx.Err()
		case <-time.After(time.Duration(ms) * time.Millisecond):
			return text("slept"), nil
		}
	})
	add("rpcerr", func(ctx context.Context, a map[string]any) (*mcp.CallToolResult, error) {
		return nil, errors.New("synthetic rpc failure")
	})
	add("stubborn", func(ctx context.Context, a map[string]any) (*mcp.CallToolResult, error) {
		time.Sleep(1500 * time.Millisecond) // ignores cancellation
		mark("stubborn-done")
		return text("stubborn done"), nil
	})
	add("freeze", func(ctx context.Context, a map[string]any) (*mcp.CallToolResult, error) {
		syscall.Kill(os.Getpid(), syscall.SIGSTOP) // stops reading stdin
		return text("thawed"), nil
	})
	add("crash", func(ctx context.Context, a map[string]any) (*mcp.CallToolResult, error) {
		os.Exit(3)
		return nil, nil
	})
	add("envkeys", func(ctx context.Context, a map[string]any) (*mcp.CallToolResult, error) {
		var ks []string
		for _, e := range os.Environ() {
			k, _, _ := strings.Cut(e, "=")
			ks = append(ks, k)
		}
		sort.Strings(ks)
		return text(strings.Join(ks, ",")), nil
	})
	_ = s.Run(context.Background(), &mcp.StdioTransport{})
}
