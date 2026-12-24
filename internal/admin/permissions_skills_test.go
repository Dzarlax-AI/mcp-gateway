package admin

import (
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
	"testing"

	"mcp-gateway/internal/audit"
	"mcp-gateway/internal/config"
	"mcp-gateway/internal/skills"
)

type fakeSkills struct{ snap *skills.Snapshot }

func (f fakeSkills) Current() *skills.Snapshot { return f.snap }

func TestPermissionsSkills(t *testing.T) {
	h, s := adminFixture(t)
	cookie, csrf := login(t, h)
	ctx := context.Background()
	const path = "/admin/connection/permissions/codex"
	dir := filepath.Join(t.TempDir(), "audit")
	var e error
	if h.audit, e = audit.New(dir); e != nil {
		t.Fatal(e)
	}
	source := fakeSkills{&skills.Snapshot{
		Skills:   []skills.Skill{{Name: "alpha-notes", Description: `<script>alert("x")</script>`}, {Name: "beta-notes", Description: "Synthetic beta"}},
		Problems: []skills.Problem{{Folder: "broken-folder", Reason: "synthetic reason"}},
	}}
	h.skills = source

	granted := func() []string {
		snap, _ := s.ReadSnapshot(ctx)
		return snap.Config.Principals["codex"].SkillAllowlist
	}
	// form builds a current legacy_shared submission with the given fields.
	form := func(extra ...string) url.Values {
		snap, _ := s.ReadSnapshot(ctx)
		f := url.Values{"csrf": {csrf}, "revision": {fmt.Sprint(snap.Revision)}, "policy": {config.LegacyShared}}
		for _, key := range extra {
			f.Add(key, "1")
		}
		return f
	}
	post := func(f url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "http://127.0.0.1:8081"+path, strings.NewReader(f.Encode()))
		req.AddCookie(cookie)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "http://127.0.0.1:8081")
		req.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	response := func(w *httptest.ResponseRecorder) map[string]bool {
		t.Helper()
		var body struct {
			Skills map[string]bool `json:"skills"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		return body.Skills
	}
	page := func() string {
		t.Helper()
		w := request(h, "GET", path, nil, cookie)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		return w.Body.String()
	}

	body := page()
	for _, want := range []string{`name="skills_present"`, `name="skill:alpha-notes"`, "Synthetic beta", "&lt;script&gt;", "broken-folder", "synthetic reason", "grants no tool access", "read all its files"} {
		if !strings.Contains(body, want) {
			t.Fatal("page missing", want)
		}
	}
	if strings.Contains(body, "<script>alert") || strings.Contains(body, "Skills are disabled") {
		t.Fatal("unescaped description or wrong disabled note")
	}

	// A legacy principal saves skills without a policy change; names are sorted.
	got := response(post(form("skills_present", "skill:beta-notes", "skill:alpha-notes")))
	if !reflect.DeepEqual(got, map[string]bool{"alpha-notes": true, "beta-notes": true}) || !reflect.DeepEqual(granted(), []string{"alpha-notes", "beta-notes"}) {
		t.Fatal("save", got, granted())
	}
	snap, _ := s.ReadSnapshot(ctx)
	if p := snap.Config.Principals["codex"]; p.AccessPolicy != config.LegacyShared || len(p.ToolAllowlist) != 0 {
		t.Fatal("skills changed tool access")
	}

	// No marker: saved skills are preserved, and skill fields are rejected.
	response(post(form()))
	if len(granted()) != 2 {
		t.Fatal("marker absent dropped skills")
	}
	before, _ := s.ReadSnapshot(ctx)
	twice := form("skills_present", "skills_present")
	wrong := form()
	wrong.Set("skills_present", "0")
	repeated := form("skills_present", "skill:alpha-notes", "skill:alpha-notes")
	for name, f := range map[string]url.Values{
		"no marker": form("skill:alpha-notes"), "marker twice": twice, "marker value": wrong, "repeated": repeated,
		"unknown": form("skills_present", "skill:gamma-notes"), "invalid": form("skills_present", "skill:Bad_Name"),
		"reserved": form("skills_present", "skill:anthropic-skills"), "other key": form("skills_present", "skills"),
	} {
		if w := post(f); w.Code != 400 {
			t.Fatal(name, w.Code, w.Body.String())
		}
	}
	stale := form("skills_present")
	stale.Set("revision", fmt.Sprint(before.Revision-1))
	if post(stale).Code != 409 {
		t.Fatal("stale revision")
	}
	forged := form("skills_present")
	forged.Set("csrf", "bad")
	if post(forged).Code != 403 {
		t.Fatal("csrf")
	}
	if after, _ := s.ReadSnapshot(ctx); after.Revision != before.Revision {
		t.Fatal("rejected save wrote")
	}

	// A failed no-JS save keeps the submitted skill selection.
	failed := request(h, "POST", path, form("skills_present", "skill:beta-notes", "skill:gamma-notes"), cookie)
	draft := failed.Body.String()
	if failed.Code != 400 || !strings.Contains(draft, `name="skill:beta-notes" value="1" checked`) || strings.Contains(draft, `name="skill:alpha-notes" value="1" checked`) {
		t.Fatal("draft not re-rendered", failed.Code)
	}

	// A granted name that is no longer published can be kept or removed.
	source.snap.Skills = source.snap.Skills[1:]
	if body = page(); !strings.Contains(body, `name="skill:alpha-notes" value="1" checked`) || !strings.Contains(body, "Not published") {
		t.Fatal("unpublished grant hidden")
	}
	response(post(form("skills_present", "skill:alpha-notes", "skill:beta-notes")))
	if len(granted()) != 2 {
		t.Fatal("unpublished grant not kept")
	}
	got = response(post(form("skills_present", "skill:beta-notes")))
	if !reflect.DeepEqual(got, map[string]bool{"alpha-notes": false, "beta-notes": true}) || !reflect.DeepEqual(granted(), []string{"beta-notes"}) {
		t.Fatal("remove unpublished", got, granted())
	}

	// Disabled with a saved grant: the block stays so it can be cleared.
	h.skills = nil
	if body = page(); !strings.Contains(body, "Skills are disabled") || !strings.Contains(body, `name="skill:beta-notes"`) || strings.Contains(body, "broken-folder") {
		t.Fatal("disabled block")
	}
	got = response(post(form("skills_present")))
	if !reflect.DeepEqual(got, map[string]bool{"beta-notes": false}) || granted() != nil {
		t.Fatal("clear while disabled", got, granted())
	}
	snap, _ = s.ReadSnapshot(ctx)
	if doc, _ := json.Marshal(snap.Config); strings.Contains(string(doc), "skill_allowlist") {
		t.Fatal("empty list kept in document")
	}
	if body = page(); strings.Contains(body, "Skills") || strings.Contains(body, "skills_present") {
		t.Fatal("block shown without feature or grants")
	}
	if w := post(form()); w.Code != 200 || strings.Contains(w.Body.String(), `"skills"`) {
		t.Fatal("irrelevant response", w.Body.String())
	}

	// A page still open on the cleared block saves again and needs a map back.
	if got = response(post(form("skills_present"))); got == nil {
		t.Fatal("no skill decisions for a form with the skill block")
	}

	files, e := filepath.Glob(filepath.Join(dir, "*"))
	if e != nil || len(files) == 0 {
		t.Fatal("no audit files", e)
	}
	var log strings.Builder
	for _, file := range files {
		data, e := os.ReadFile(file)
		if e != nil {
			t.Fatal(e)
		}
		log.Write(data)
	}
	for _, want := range []string{`"skills_added":["alpha-notes","beta-notes"]`, `"skills_removed":["alpha-notes"]`, `"skills_removed":["beta-notes"]`} {
		if !strings.Contains(log.String(), want) {
			t.Fatal("audit missing", want, log.String())
		}
	}
}
