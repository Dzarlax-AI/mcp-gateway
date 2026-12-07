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

// Bool parses the named environment variable with Parse.
func Bool(name string) (bool, error) {
	return Parse(os.Getenv(name))
}
