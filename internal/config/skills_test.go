package config

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestSkillAllowlist(t *testing.T) {
	t.Setenv("SKILL_TEST_TOKEN", "synthetic-skill-token-123456")
	doc := func(extra string) []byte {
		return []byte(`{"registry_version":2,"servers":{},"principals":{"a":{"access_policy":"legacy_shared","tool_allowlist":{},"token_env":"SKILL_TEST_TOKEN","grants":{}` + extra + `}}}`)
	}
	// Documents without the field stay valid and are written back without it.
	for _, extra := range []string{"", `,"skill_allowlist":[]`} {
		c, e := Decode(doc(extra))
		if e != nil {
			t.Fatal(extra, e)
		}
		if b, _ := json.Marshal(c); strings.Contains(string(b), "skill_allowlist") {
			t.Fatal(string(b))
		}
	}
	c, e := Decode(doc(`,"skill_allowlist":["alpha","b2-c"]`))
	if e != nil || len(c.Principals["a"].SkillAllowlist) != 2 {
		t.Fatal(c, e)
	}
	if c, e = Clone(c); e != nil || len(c.Principals["a"].SkillAllowlist) != 2 {
		t.Fatal("clone lost skills", e)
	}
	many := []string{}
	for i := range MaxSkillAllowlist + 1 {
		many = append(many, fmt.Sprintf("s%d", i))
	}
	tooMany, _ := json.Marshal(many)
	for _, bad := range []string{`["alpha","alpha"]`, `["Alpha"]`, `["a--b"]`, `["-a"]`, `["a-"]`, `["a/b"]`, `[".."]`, `[""]`, `["anthropic-skills"]`, `["` + strings.Repeat("a", 65) + `"]`, `["a\n"]`, string(tooMany)} {
		if _, e := Decode(doc(`,"skill_allowlist":` + bad)); e == nil {
			t.Fatal("accepted", bad)
		}
	}
	if _, e := Decode(doc(`,"Skill_Allowlist":["alpha"]`)); e == nil {
		t.Fatal("accepted a non-canonical field")
	}
}
