package admin

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

func TestServerAttentionOrderAndCounts(t *testing.T) {
	sv := serverView{Failed: "2026-01-01T00:00:00Z", StaleReads: 2, Unclassified: 5}
	sv.RouteUndefined = true
	want := []attentionItem{{"route_undefined", "Route undefined"}, {"check_failed", "Check failed"}, {"stale_reads", "2 stale reads"}, {"unclassified", "3 unclassified"}}
	if got := sv.Attention(); !reflect.DeepEqual(got, want) {
		t.Fatalf("attention: %+v", got)
	}
	if got := (serverView{}).Attention(); got != nil {
		t.Fatalf("healthy server needs attention: %+v", got)
	}
}

func TestNotCheckedOnlyWithoutCatalogOrFailure(t *testing.T) {
	for _, c := range []struct {
		sv   serverView
		want bool
	}{
		{serverView{BatchClassified: true}, true},
		{serverView{BatchClassified: true, CatalogKnown: true}, false},
		{serverView{BatchClassified: true, Failed: "2026-01-01T00:00:00Z"}, false},
		{serverView{}, false},
	} {
		if got := c.sv.NotChecked(); got != c.want {
			t.Fatalf("%+v: got %v", c.sv, got)
		}
	}
}

func TestOpenGroupPrefersToolsWaitingForReview(t *testing.T) {
	cases := []struct {
		kinds []string
		want  string
	}{
		{[]string{"write", "unknown", "read"}, "unknown"},
		{[]string{"write", "read"}, "read"},
		{[]string{"write"}, "write"},
		{nil, "read"},
	}
	for _, c := range cases {
		sv := serverView{}
		for _, k := range c.kinds {
			sv.Tools = append(sv.Tools, toolView{OperationKind: k})
		}
		if got := sv.OpenGroup(); got != c.want {
			t.Fatalf("%v: got %s want %s", c.kinds, got, c.want)
		}
	}
}

func TestWorkspaceOpensOnlyTheChosenGroup(t *testing.T) {
	sv := serverView{ID: "s", Tools: []toolView{{Name: "w", OperationKind: "write"}, {Name: "u", OperationKind: "unknown"}}}
	p := workspacePage{page: page{Servers: []serverView{sv}}}
	p.Selected = &p.Servers[0]
	var out bytes.Buffer
	if err := workspaceTpl.Execute(&out, p); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	if !strings.Contains(html, `data-group="unknown" open>`) || strings.Contains(html, `data-group="read" open>`) || strings.Contains(html, `data-group="write" open>`) {
		t.Fatal("wrong default group")
	}
	if !strings.Contains(html, `data-attention="false"`) || !strings.Contains(html, `data-attention-list hidden>`) {
		t.Fatal("server without attention must render an empty hidden list")
	}
	if !strings.Contains(html, `data-stale-banner hidden>`) {
		t.Fatal("stale banner must be rendered hidden so actions can reveal it")
	}
}

func TestClientAttention(t *testing.T) {
	cases := []struct {
		k    keyView
		want []attentionItem
	}{
		{keyView{Legacy: true}, nil},
		{keyView{}, []attentionItem{{"no_tools", "No tools"}}},
		{keyView{Configured: 73, Effective: 71}, []attentionItem{{"unavailable", "2 unavailable"}}},
		{keyView{Configured: 5, Effective: 5}, nil},
	}
	for _, c := range cases {
		if got := c.k.Attention(); !reflect.DeepEqual(got, c.want) {
			t.Fatalf("%+v: %+v", c.k, got)
		}
	}
}

func TestConnectionPageChipsNewClientAndConstraintsColumn(t *testing.T) {
	h, _ := adminFixture(t)
	v := connectionView{Keys: []keyView{{ID: "a", Name: "Laptop", Configured: 3, Effective: 1}, {ID: "b", Name: "Phone", Configured: 2, Effective: 2}}}
	v.Selected = &v.Keys[0]
	v.Permission = &permissionView{Principal: "a", Policy: "restricted", Groups: []permissionGroup{
		{Server: "plain", Rows: []permissionRow{{Server: "plain", Tool: "x"}}},
		{Server: "legacy", Rows: []permissionRow{{Server: "legacy", Tool: "y", Constraints: `{"k":"v"}`}}},
	}}
	var out bytes.Buffer
	if err := h.connectionTpl.Execute(&out, v); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	if !strings.Contains(html, `<span class="chip" data-attention-kind="unavailable">2 unavailable</span>`) || strings.Count(html, "data-client-attention hidden") != 1 {
		t.Fatal("client chips not rendered as expected")
	}
	if strings.Index(html, `id="new-client"`) > strings.Index(html, `id="client-search"`) {
		t.Fatal("New client must come before the client search")
	}
	if strings.Count(html, "<th>Argument constraints</th>") != 1 {
		t.Fatal("constraints column must appear only in the group that has constraints")
	}
}

func TestAddServerFormShowsEssentialsFirst(t *testing.T) {
	var out bytes.Buffer
	if err := workspaceTpl.Execute(&out, workspacePage{page: page{Draft: map[string]string{}}}); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	form := html[strings.Index(html, `<section id="add-server">`):]
	form = form[:strings.Index(form, "</section>")]
	order := []string{`name="url"`, `name="https_consent"`, `name="id"`, `name="description"`, `name="auth_mode"`, `name="auth_header"`, `name="secret"`, `<details class="more-options">`, `name="keywords"`}
	last := -1
	for _, f := range order {
		i := strings.Index(form, f)
		if i <= last {
			t.Fatalf("%s out of order", f)
		}
		last = i
	}
	for _, want := range []string{`<label data-auth-field="header">Header name<input name="auth_header" value="X-API-Key"`, `<label data-auth-field="bearer header">Secret`, `<label data-consent>`} {
		if !strings.Contains(form, want) {
			t.Fatalf("missing %s", want)
		}
	}
}
