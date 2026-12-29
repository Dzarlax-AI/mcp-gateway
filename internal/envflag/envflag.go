// Package envflag parses optional boolean environment switches consistently.
package envflag

import (
	"errors"
	"os"
	"strconv"
)

// ErrInvalid reports a non-empty value that strconv.ParseBool rejects.
var ErrInvalid = errors.New("invalid boolean")

// Parse treats an empty value as false and otherwise accepts strconv.ParseBool forms.
func Parse(raw string) (bool, error) {
	if raw == "" {
		return false, nil
	}
	enabled, err := strconv.ParseBool(raw)
	if err != nil {
		return false, ErrInvalid
	}
	return enabled, nil
}

// SkillTools reports whether the gateway offers list_skills and read_skill. The
// tools flag is not even parsed while skills are off, so one flag rolls back both.
func SkillTools() (bool, error) {
	enabled, err := Bool("GATEWAY_SKILLS_ENABLED")
	if err != nil {
		return false, errors.New("GATEWAY_SKILLS_ENABLED must be a boolean")
	}
	if !enabled {
		return false, nil
	}
	tools, err := Bool("GATEWAY_SKILLS_TOOLS_ENABLED")
	if err != nil {
		return false, errors.New("GATEWAY_SKILLS_TOOLS_ENABLED must be a boolean")
	}
	return tools, nil
}

// Bool parses the named environment variable with Parse.
func Bool(name string) (bool, error) {
	return Parse(os.Getenv(name))
}
