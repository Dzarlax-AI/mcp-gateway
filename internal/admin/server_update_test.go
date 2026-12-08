package admin

import (
	"context"
	"encoding/json"
	"mcp-gateway/internal/config"
	"net/url"
	"strings"
	"testing"
)

func values(csrf string, rev int64) url.Values {
	b, _ := json.Marshal(rev)
	return url.Values{"csrf": {csrf}, "revision": {string(b)}}
}

func TestServerUpdateAuthChangesClearManualReadApproval(t *testing.T) {
	for _, mode := range []string{"replacement", "header", "none"} {
		t.Run(mode, func(t *testing.T) {
			h, s := adminFixture(t)
			cookie, csrf := login(t, h)
			snap, _ := s.ReadSnapshot(context.Background())
			token := "synthetic-original-upstream-token"
			snap.Config.Servers["ha"] = config.Server{URL: "http://127.0.0.1:18082/mcp", Enabled: true, TokenRef: "ha", Tools: map[string]config.Tool{"llm__GetDateTime": {Enabled: true, AccessMode: "shared", OperationKind: "read", OperationContractHash: strings.Repeat("ab", 32)}}}
			snap, e := s.CompareAndSwap(context.Background(), snap.Revision, snap.Config, map[string]*string{"ha": &token})
			if e != nil {
				t.Fatal(e)
			}
			f := values(csrf, snap.Revision)
			f.Set("url", snap.Config.Servers["ha"].URL)
			f.Set("auth_mode", "bearer")
			switch mode {
			case "replacement":
				f.Set("secret", "synthetic-replacement-upstream-token")
			case "header":
				f.Set("auth_mode", "header")
				f.Set("auth_header", "X-API-Key")
			case "none":
				f.Set("auth_mode", "none")
			}
			if code := request(h, "POST", "/admin/servers/ha/update", f, cookie).Code; code != 303 {
				t.Fatalf("update %d", code)
			}
			snap, _ = s.ReadSnapshot(context.Background())
			tool := snap.Config.Servers["ha"].Tools["llm__GetDateTime"]
			if tool.OperationKind != "" || tool.OperationContractHash != "" {
				t.Fatal("connection change kept manual read approval")
			}
		})
	}
}
