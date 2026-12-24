package policy

import (
	"testing"

	"mcp-gateway/internal/config"
)

func TestSkill(t *testing.T) {
	c := &config.Config{RegistryVersion: config.RegistryVersion, Principals: map[string]config.Principal{
		"a": {AccessPolicy: config.Restricted, SkillAllowlist: []string{"alpha"}},
		"b": {AccessPolicy: config.LegacyShared},
	}}
	if !Skill(c, "a", "alpha") || Skill(c, "a", "beta") || Skill(c, "b", "alpha") || Skill(c, "missing", "alpha") || Skill(nil, "a", "alpha") {
		t.Fatal("skill policy")
	}
	c.RegistryVersion = 1
	if Skill(c, "a", "alpha") {
		t.Fatal("old document")
	}
}
