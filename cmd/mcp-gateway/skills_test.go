package main

import (
	"strings"
	"testing"
)

func TestSkillsEnvironment(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name, enabled, tools, dir string
		source, offered           bool
		fail                      string
	}{
		{name: "all unset"},
		{name: "skills only", enabled: "true", dir: dir, source: true},
		{name: "skills and tools", enabled: "true", tools: "true", dir: dir, source: true, offered: true},
		{name: "tools flag is ignored without skills", tools: "private-value", dir: "relative"},
		{name: "invalid tools flag", enabled: "true", tools: "private-value", dir: dir, fail: "GATEWAY_SKILLS_TOOLS_ENABLED must be a boolean"},
		{name: "invalid skills flag", enabled: "private-value", fail: "GATEWAY_SKILLS_ENABLED must be a boolean"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GATEWAY_SKILLS_ENABLED", tc.enabled)
			t.Setenv("GATEWAY_SKILLS_TOOLS_ENABLED", tc.tools)
			t.Setenv("GATEWAY_SKILLS_DIR", tc.dir)
			source, tools, e := skillsFromEnv()
			if tc.fail != "" {
				if e == nil || e.Error() != tc.fail || strings.Contains(e.Error(), "private-value") {
					t.Fatal(e)
				}
				return
			}
			if e != nil || (source != nil) != tc.source || tools != tc.offered {
				t.Fatal(source, tools, e)
			}
		})
	}
}
