package upstream

import (
	"sort"
	"strconv"
	"strings"

	js "github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

const (
	argumentErrorText = "arguments do not match upstream schema"
	maxArgumentIssues = 3
	maxArgumentDepth  = 4
	maxMissingNames   = 5
	maxArgumentCode   = 128
)

// ArgumentIssue is one schema violation described without argument values.
// Path holds only property names the schema declares (or array indexes),
// Rule is a JSON Schema keyword and Detail uses schema names and JSON type
// names only, so the text is safe to return to the caller and to audit.
type ArgumentIssue struct {
	Path   string
	Rule   string
	Detail string
}

// ArgumentError reports why arguments fail an upstream input schema.
type ArgumentError struct {
	Issues []ArgumentIssue
}

func (e *ArgumentError) Error() string {
	if e == nil || len(e.Issues) == 0 {
		return argumentErrorText
	}
	parts := make([]string, 0, len(e.Issues))
	for _, issue := range e.Issues {
		s := issue.Path + ": " + issue.Rule
		if issue.Detail != "" {
			s += " (" + issue.Detail + ")"
		}
		parts = append(parts, s)
	}
	return argumentErrorText + ": " + strings.Join(parts, "; ")
}

// Code is a bounded value-free summary of the first issue, such as
// "type:/since", for audit events. Long paths are cut at a segment boundary
// and end in "/*" so the code stays within maxArgumentCode bytes, well below
// the audit sink's per-field limit; the caller-facing Error keeps the full path.
func (e *ArgumentError) Code() string {
	if e == nil || len(e.Issues) == 0 {
		return "schema"
	}
	prefix, path := e.Issues[0].Rule+":", e.Issues[0].Path
	if len(prefix)+len(path) <= maxArgumentCode {
		return prefix + path
	}
	path = path[:maxArgumentCode-len(prefix)-len("/*")]
	if i := strings.LastIndexByte(path, '/'); i > 0 {
		path = path[:i]
	} else {
		path = ""
	}
	return prefix + path + "/*"
}

// describeArguments converts a validation failure into at most
// maxArgumentIssues sorted issues.
func describeArguments(schema any, err *js.ValidationError) *ArgumentError {
	var leaves []*js.ValidationError
	var walk func(*js.ValidationError)
	walk = func(v *js.ValidationError) {
		if v == nil {
			return
		}
		if len(v.Causes) == 0 {
			leaves = append(leaves, v)
			return
		}
		for _, c := range v.Causes {
			walk(c)
		}
	}
	walk(err)
	seen := map[ArgumentIssue]bool{}
	issues := []ArgumentIssue{}
	for _, leaf := range leaves {
		issue := ArgumentIssue{Path: schemaPath(schema, leaf.InstanceLocation), Rule: keyword(leaf.ErrorKind)}
		switch k := leaf.ErrorKind.(type) {
		case *kind.Type:
			want := []string{}
			for _, w := range k.Want {
				if jsonType(w) {
					want = append(want, w)
				}
			}
			if len(want) > 0 && jsonType(k.Got) {
				issue.Detail = "expected " + strings.Join(want, " or ") + ", got " + k.Got
			}
		case *kind.Required:
			missing := []string{}
			for _, name := range k.Missing {
				if schemaName(name) && len(missing) < maxMissingNames {
					missing = append(missing, name)
				}
			}
			if len(missing) > 0 {
				issue.Detail = "missing " + strings.Join(missing, ", ")
			}
		}
		if !seen[issue] {
			seen[issue] = true
			issues = append(issues, issue)
		}
	}
	sort.Slice(issues, func(i, j int) bool {
		if issues[i].Path != issues[j].Path {
			return issues[i].Path < issues[j].Path
		}
		if issues[i].Rule != issues[j].Rule {
			return issues[i].Rule < issues[j].Rule
		}
		return issues[i].Detail < issues[j].Detail
	})
	if len(issues) > maxArgumentIssues {
		issues = issues[:maxArgumentIssues]
	}
	return &ArgumentError{Issues: issues}
}

// schemaPath follows the instance location through declared properties and
// array items only; anything else, such as a caller-chosen key, becomes "*".
func schemaPath(schema any, location []string) string {
	parts := []string{}
	node := schema
	for _, seg := range location {
		if len(parts) == maxArgumentDepth {
			parts = append(parts, "*")
			break
		}
		m, _ := node.(map[string]any)
		if props, ok := m["properties"].(map[string]any); ok && schemaName(seg) {
			if next, ok := props[seg]; ok {
				parts = append(parts, seg)
				node = next
				continue
			}
		}
		if items, ok := m["items"].(map[string]any); ok && arrayIndex(seg) {
			parts = append(parts, seg)
			node = items
			continue
		}
		parts = append(parts, "*")
		break
	}
	return "/" + strings.Join(parts, "/")
}

func keyword(k js.ErrorKind) string {
	if k == nil {
		return "schema"
	}
	path := k.KeywordPath()
	if len(path) == 0 {
		if _, ok := k.(*kind.FalseSchema); ok {
			return "false"
		}
		return "schema"
	}
	w := path[0]
	if len(w) == 0 || len(w) > 32 {
		return "schema"
	}
	for _, r := range w {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '$') {
			return "schema"
		}
	}
	return w
}

func schemaName(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return false
		}
	}
	return true
}

func arrayIndex(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 0 && n < 1<<20 && strconv.Itoa(n) == s
}

func jsonType(s string) bool {
	switch s {
	case "null", "boolean", "object", "array", "number", "integer", "string":
		return true
	}
	return false
}
