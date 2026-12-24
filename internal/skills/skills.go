// Package skills loads operator-owned Agent Skills from a read-only directory
// into immutable snapshots. It grants no access: callers apply policy.Skill.
package skills

import (
	"encoding/json"
	"strings"
	"time"

	"mcp-gateway/internal/config"
)

const (
	// URIPrefix is the organizational prefix of every skill owned by the gateway.
	URIPrefix = "skill://gw/"
	// EntryFile is the required file at the root of each skill.
	EntryFile = "SKILL.md"

	MaxSkills       = 100
	MaxListBytes    = 512 << 10
	MaxFiles        = 64
	MaxSkillBytes   = 2 << 20
	MaxFileBytes    = 128 << 10
	MaxCatalogBytes = 32 << 20
	MaxHeaderBytes  = 32 << 10 // frontmatter rendered as JSON
	MaxURIBytes     = 256      // also the audit field limit
	MaxPathSegments = 10       // including the skill folder
	RefreshInterval = 60 * time.Second
)

// File is one published file. Digest, Size and Data describe the same bytes.
type File struct {
	Path   string // slash-separated, relative to the skill folder
	URI    string
	Digest string // "sha256:" + 64 lowercase hex digits
	Size   int
	MIME   string
	Data   []byte // must not be modified
}

// Skill is one published skill. Files are sorted by path and include SKILL.md.
type Skill struct {
	Name        string
	Description string
	URI         string          // address of SKILL.md
	Frontmatter json.RawMessage // the complete SKILL.md header as a JSON object
	Files       []File
}

// File returns the published file at a relative path.
func (s *Skill) File(path string) (*File, bool) {
	for i := range s.Files {
		if s.Files[i].Path == path {
			return &s.Files[i], true
		}
	}
	return nil, false
}

// Problem explains why a folder is not published. Folder is safe to display and
// Reason is a fixed phrase; neither ever contains skill content.
type Problem struct{ Folder, Reason string }

// Snapshot is immutable. Skills are sorted by name, Problems by folder.
type Snapshot struct {
	Skills   []Skill
	Problems []Problem
}

// Get returns the published skill with this name.
func (s *Snapshot) Get(name string) (*Skill, bool) {
	if s == nil {
		return nil, false
	}
	for i := range s.Skills {
		if s.Skills[i].Name == name {
			return &s.Skills[i], true
		}
	}
	return nil, false
}

// Source provides the current snapshot; it never returns nil.
type Source interface{ Current() *Snapshot }

// FileURI is the address of a file inside a skill.
func FileURI(name, path string) string { return URIPrefix + name + "/" + path }

// ParseURI splits an exact skill file address. Escapes, queries, empty, hidden and
// parent segments are rejected, so an accepted URI has exactly one spelling.
func ParseURI(uri string) (name, path string, ok bool) {
	if len(uri) > MaxURIBytes || !strings.HasPrefix(uri, URIPrefix) {
		return "", "", false
	}
	name, path, ok = strings.Cut(uri[len(URIPrefix):], "/")
	if !ok || !config.ValidSkillName(name) || !ValidPath(path) {
		return "", "", false
	}
	return name, path, true
}

// ValidPath accepts relative paths made of visible [A-Za-z0-9._-] segments.
func ValidPath(path string) bool {
	segments := strings.Split(path, "/")
	if len(segments)+1 > MaxPathSegments {
		return false
	}
	for _, segment := range segments {
		if segment == "" || segment[0] == '.' {
			return false
		}
		for i := 0; i < len(segment); i++ {
			c := segment[i]
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '.' && c != '-' && c != '_' {
				return false
			}
		}
	}
	return true
}
