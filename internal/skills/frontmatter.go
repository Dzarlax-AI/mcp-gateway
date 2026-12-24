package skills

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	maxHeaderDepth      = 16
	maxDescriptionRunes = 1024
	maxSafeInteger      = 1<<53 - 1
)

const (
	reasonEncoding   = "SKILL.md is not UTF-8 without a byte order mark"
	reasonDelimiters = "frontmatter must start with a --- line and be closed by a --- line"
	reasonCharacters = "frontmatter contains a forbidden control or line break character"
	reasonMarker     = "frontmatter must not contain --- or a document marker"
	reasonYAML       = "frontmatter is not a single valid YAML document"
	reasonMapping    = "frontmatter must be a non-empty mapping"
	reasonFeature    = "frontmatter must not use anchors, aliases, tags or merge keys"
	reasonKey        = "frontmatter keys must be unique strings other than __proto__"
	reasonDepth      = "frontmatter is nested too deeply"
	reasonQuote      = "frontmatter has an ambiguous unquoted value or key; quote it"
	reasonNumber     = "frontmatter number is out of range; quote it"
	reasonName       = "frontmatter name must be a non-empty string"
	reasonDesc       = "frontmatter description must be a string of 1 to 1024 characters"
	reasonHeaderSize = "frontmatter is too large"
	reasonTab        = "frontmatter must be indented with spaces, not tabs"
	reasonAmpersand  = "frontmatter needs a space after & unless it is inside a word"
	reasonLastBlock  = "frontmatter must not end with a | or > block; use |- or >-, or move the field up"
	reasonLine       = "frontmatter quotes and brackets must close on the line where they open; use >- for long text"
)

var (
	plainInt   = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
	emptyItem  = regexp.MustCompile(`(?m)^ *(- +)+-[ \t]*(#.*)?$`)
	tabIndent  = regexp.MustCompile(`(?m)^ *\t`)
	ampersand  = regexp.MustCompile(`(?m)(^|[^\pL\pN])&[^ \n]`)
	blockStart = regexp.MustCompile(`^[|>][-+0-9]*([ \t]|$)`)
	plainFloat = regexp.MustCompile(`^-?(0|[1-9][0-9]*)\.[0-9]+$`)
	// Spellings that some YAML 1.1 or 1.2 parser reads as something but a string.
	retyped = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^(y|n|yes|no|on|off|true|false|null|[-+]?\.(inf|nan)|=|<<|[-+]?\.)$`),
		regexp.MustCompile(`^[-+]?_*(\.[0-9_]+|[0-9][0-9_]*(\.[0-9_]*)?)([eE][-+]?[0-9_]+)?$`),
		regexp.MustCompile(`^[-+]?_*0_*[xXoObB][0-9a-fA-F_]+$`),
		regexp.MustCompile(`^[-+]?_*[0-9][0-9_]*(:[0-5]?[0-9])+(\.[0-9_]*)?$`),
		regexp.MustCompile(`^[0-9]{4}-[0-9]{1,2}-[0-9]{1,2}($|[Tt \t])`),
	}
)

// parseFrontmatter returns the SKILL.md header as JSON. Clients compare it with
// what their own YAML parser reads, so anything parsers disagree on is refused.
// An empty reason means success.
func parseFrontmatter(b []byte) (name, description string, header json.RawMessage, reason string) {
	fail := func(r string) (string, string, json.RawMessage, string) { return "", "", nil, r }
	if !utf8.Valid(b) || bytes.HasPrefix(b, []byte("\ufeff")) {
		return fail(reasonEncoding)
	}
	text, ok := headerText(string(b))
	if !ok {
		return fail(reasonDelimiters)
	}
	for _, r := range text {
		if r < 0x20 && r != '\n' && r != '\t' || r >= 0x7f && r <= 0x9f || r == 0x2028 || r == 0x2029 || r == 0xfeff || r == 0xfffe || r == 0xffff {
			return fail(reasonCharacters)
		}
	}
	// Some clients split the header at any "---", not only at a full line.
	if strings.Contains(text, "---") || strings.HasPrefix(text, "...") || strings.Contains(text, "\n...") {
		return fail(reasonMarker)
	}
	if tabIndent.MatchString(text) {
		return fail(reasonTab)
	}
	// js-yaml attaches the next item of the outer list to an empty inner one.
	if emptyItem.MatchString(text) {
		return fail(reasonQuote)
	}
	root, ok := decodeDocument(text)
	if !ok {
		return fail(reasonYAML)
	}
	if root == nil || root.Kind != yaml.MappingNode || len(root.Content) == 0 {
		return fail(reasonMapping)
	}
	c := newConverter(text)
	value, reason := c.value(root, 1, false)
	if reason != "" {
		return fail(reason)
	}
	// Claude's rules for headers ask for this even inside quotes.
	if ampersand.MatchString(text) {
		return fail(reasonAmpersand)
	}
	// Some clients drop the newline before the closing ---, which changes a
	// block value at the very end.
	if root, ok = decodeDocument(strings.TrimSuffix(text, "\n")); !ok || root == nil {
		return fail(reasonYAML)
	}
	if trimmed, reason := c.value(root, 1, false); reason != "" || !reflect.DeepEqual(trimmed, value) {
		return fail(reasonLastBlock)
	}
	fields := value.(map[string]any)
	name, ok = fields["name"].(string)
	if !ok || name == "" {
		return fail(reasonName)
	}
	description, ok = fields["description"].(string)
	if !ok || strings.TrimSpace(description) == "" || utf8.RuneCountInString(description) > maxDescriptionRunes {
		return fail(reasonDesc)
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(fields) != nil {
		return fail(reasonYAML)
	}
	header = bytes.TrimSuffix(out.Bytes(), []byte("\n"))
	if len(header) > MaxHeaderBytes {
		return fail(reasonHeaderSize)
	}
	return name, description, header, ""
}

// headerText returns the lines between the delimiters, each with its newline.
func headerText(s string) (string, bool) {
	rest, ok := strings.CutPrefix(s, "---\n")
	if !ok {
		return "", false
	}
	for at := 0; at <= len(rest); {
		line, _, more := strings.Cut(rest[at:], "\n")
		if line == "---" {
			return rest[:at], true
		}
		if !more {
			break
		}
		at += len(line) + 1
	}
	return "", false
}

// decodeDocument reads at most one document; a nil node means there was none.
func decodeDocument(text string) (root *yaml.Node, ok bool) {
	// yaml.v3 can panic on internal errors.
	defer func() {
		if recover() != nil {
			root, ok = nil, false
		}
	}()
	d := yaml.NewDecoder(strings.NewReader(text))
	var doc, extra yaml.Node
	if err := d.Decode(&doc); err != nil {
		return nil, errors.Is(err, io.EOF)
	}
	if !errors.Is(d.Decode(&extra), io.EOF) || len(doc.Content) != 1 {
		return nil, false
	}
	return doc.Content[0], true
}

// converter keeps the source lines as runes, because node columns count runes and
// decoding a long line for every node on it would be quadratic.
type converter struct{ lines [][]rune }

func newConverter(text string) converter {
	lines := strings.Split(text, "\n")
	c := converter{lines: make([][]rune, len(lines))}
	for i, line := range lines {
		c.lines[i] = []rune(line)
	}
	return c
}

// marked reports a tag or anchor. yaml.v3 forgets the non-specific "!" tag, so
// look at the source where the node starts.
func (c *converter) marked(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode || n.Anchor != "" || n.Style&yaml.TaggedStyle != 0 {
		return true
	}
	if n.Line < 1 || n.Line > len(c.lines) {
		return false
	}
	line, at := c.lines[n.Line-1], n.Column-1
	return at >= 0 && at < len(line) && (line[at] == '!' || line[at] == '&')
}

// source checks how a quoted, bracketed or block value is written. Parsers
// disagree on continuation lines, on "#" without a space before it, and on
// "?" and a lone "-" inside brackets. The parsed node no longer shows these.
func (c *converter) source(n *yaml.Node) string {
	quoted := n.Kind == yaml.ScalarNode && n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0
	block := n.Kind == yaml.ScalarNode && n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0
	flow := n.Kind != yaml.ScalarNode && n.Style&yaml.FlowStyle != 0
	if !quoted && !block && !flow {
		return ""
	}
	if n.Line < 1 || n.Line > len(c.lines) {
		return reasonYAML
	}
	line := c.lines[n.Line-1]
	if n.Column < 1 || n.Column > len(line) {
		return reasonYAML
	}
	line = line[n.Column-1:]
	if block {
		if !blockStart.MatchString(string(line)) {
			return reasonQuote
		}
		return ""
	}
	at := func(i int) rune {
		if i < len(line) {
			return line[i]
		}
		return ' '
	}
	depth, token := 0, true // token: a new flow item starts here
	for i := 0; i < len(line); i++ {
		r := line[i]
		switch {
		case token && (r == '"' || r == '\''):
			for i++; i < len(line) && line[i] != r; i++ {
				if r == '"' && line[i] == '\\' {
					i++
				}
			}
			// Inside single quotes '' is an escaped quote.
			for r == '\'' && at(i+1) == r && i+1 < len(line) {
				for i += 2; i < len(line) && line[i] != r; i++ {
				}
			}
			if i >= len(line) {
				return reasonLine
			}
			token = false
		case r == '[' || r == '{':
			depth++
			token = true
		case r == ']' || r == '}':
			depth--
			token = false
		case r == ',' || r == ':':
			token = true
		case r == '#' || r == '?' || token && r == '-' && strings.ContainsRune(" \t,]}", at(i+1)):
			return reasonQuote
		case r != ' ' && r != '\t':
			token = false
		}
		if depth == 0 {
			if next := at(i + 1); next != ' ' && next != '\t' && next != ':' {
				return reasonQuote
			}
			return ""
		}
	}
	return reasonLine
}

func (c *converter) value(n *yaml.Node, depth int, flow bool) (any, string) {
	if c.marked(n) {
		return nil, reasonFeature
	}
	if !flow {
		if reason := c.source(n); reason != "" {
			return nil, reason
		}
	}
	if n.Kind == yaml.ScalarNode {
		return scalar(n, flow)
	}
	if depth > maxHeaderDepth {
		return nil, reasonDepth
	}
	flow = flow || n.Style&yaml.FlowStyle != 0
	switch n.Kind {
	case yaml.SequenceNode:
		list := make([]any, 0, len(n.Content))
		for _, child := range n.Content {
			v, reason := c.value(child, depth+1, flow)
			if reason != "" {
				return nil, reason
			}
			list = append(list, v)
		}
		return list, ""
	case yaml.MappingNode:
		fields := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind == yaml.ScalarNode && k.Style == 0 && k.Value == "<<" {
				return nil, reasonFeature
			}
			kv, reason := c.value(k, depth+1, flow)
			if reason != "" {
				return nil, reason
			}
			key, ok := kv.(string)
			if _, seen := fields[key]; !ok || seen || key == "__proto__" {
				return nil, reasonKey
			}
			v, reason := c.value(n.Content[i+1], depth+1, flow)
			if reason != "" {
				return nil, reason
			}
			fields[key] = v
		}
		return fields, ""
	}
	return nil, reasonYAML
}

func scalar(n *yaml.Node, flow bool) (any, string) {
	s := n.Value
	if n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return s, ""
	}
	// Inside [] and {} parsers disagree about ":" and "?" in unquoted text.
	if strings.Contains(s, "\t") || flow && strings.ContainsAny(s, ":?") {
		return nil, reasonQuote
	}
	switch s {
	case "", "~", "null":
		return nil, ""
	case "true":
		return true, ""
	case "false":
		return false, ""
	}
	if plainInt.MatchString(s) {
		i, err := strconv.ParseInt(s, 10, 64)
		if err != nil || i > maxSafeInteger || i < -maxSafeInteger || s == "-0" {
			return nil, reasonNumber
		}
		return json.Number(s), ""
	}
	if plainFloat.MatchString(s) {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsInf(f, 0) || f == 0 && s[0] == '-' {
			return nil, reasonNumber
		}
		return json.Number(s), ""
	}
	for _, re := range retyped {
		if re.MatchString(s) {
			return nil, reasonQuote
		}
	}
	return s, ""
}
