package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcp-gateway/internal/policy"
	"mcp-gateway/internal/skills"
)

const (
	toolListSkills = "list_skills"
	toolReadSkill  = "read_skill"
)

var (
	errSkillUnavailable = errors.New("skill unavailable")
	errSkillNotText     = errors.New("skill file is not text")
)

// skillTools serve clients without the Skills extension. Every client sees them,
// so the descriptions must not name any skill.
func skillTools() []*mcp.Tool {
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: new(false), OpenWorldHint: new(false)}
	return []*mcp.Tool{
		{Name: toolListSkills, Annotations: readOnly,
			Description: "List the gateway owner's skills this client may use: name and description of each. Skills are instructions for specific kinds of tasks.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}},
		{Name: toolReadSkill, Annotations: readOnly,
			Description: "Read a skill by name before doing a task it covers. Without path it returns the skill itself and the paths of its other files; pass a path only when the skill refers to that file.",
			InputSchema: map[string]any{"type": "object", "required": []string{"name"}, "additionalProperties": false,
				"properties": map[string]any{
					"name": map[string]any{"type": "string", "minLength": 1, "maxLength": 64, "pattern": "^[a-z0-9-]+$"},
					"path": map[string]any{"type": "string", "minLength": 1, "maxLength": skills.MaxURIBytes}}}},
	}
}

// callSkillTool applies the same rights and audit as the Skills extension. The
// arguments have already passed the tool's schema.
func (g *Gateway) callSkillTool(ctx context.Context, r *mcp.CallToolRequest) *mcp.CallToolResult {
	var headers http.Header
	if r.Extra != nil {
		headers = r.Extra.Header
	}
	if r.Params.Name == toolListSkills {
		return g.listSkills(ctx, headers)
	}
	var a struct{ Name, Path string }
	if json.Unmarshal(r.Params.Arguments, &a) != nil {
		return failure(ErrArguments)
	}
	if a.Path == "" {
		a.Path = skills.EntryFile
	}
	skill, file, e := g.skillFile(ctx, headers, toolReadSkill, skills.FileURI(a.Name, a.Path))
	if e != nil {
		return failure(skillToolError(e))
	}
	// Plain text, not JSON: a model reads Markdown better without escapes.
	content := []mcp.Content{&mcp.TextContent{Text: string(file.Data)}}
	if file.Path == skills.EntryFile {
		others := []string{}
		for _, f := range skill.Files {
			if f.Path != skills.EntryFile && utf8.Valid(f.Data) {
				others = append(others, f.Path)
			}
		}
		if len(others) > 0 {
			content = append(content, &mcp.TextContent{Text: "Other files of this skill, readable with read_skill and path: " + strings.Join(others, ", ")})
		}
	}
	return &mcp.CallToolResult{Content: content}
}

func (g *Gateway) listSkills(ctx context.Context, headers http.Header) *mcp.CallToolResult {
	c, principal, _, e := g.skillPrincipal(ctx, headers)
	if e != nil {
		return failure(skillToolError(e))
	}
	type item struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	items := []item{}
	for _, s := range g.Skills.Current().Skills {
		if policy.Skill(c, principal, s.Name) {
			items = append(items, item{s.Name, s.Description})
		}
	}
	b, _ := json.Marshal(map[string]any{"skills": items})
	// Text only: a structured copy would double a list that can reach 100 KB.
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
}

// skillToolError keeps forbidden, unknown and malformed addresses indistinguishable.
func skillToolError(e error) error {
	if errors.Is(e, errSkillNotText) { // reachable only for a granted skill
		return e
	}
	var rpc *jsonrpc.Error
	if errors.As(e, &rpc) && (rpc.Code == jsonrpc.CodeInternalError || rpc.Code == jsonrpc.CodeInvalidRequest) {
		return errors.New(rpc.Message) // a fixed phrase from skillPrincipal
	}
	return errSkillUnavailable
}
