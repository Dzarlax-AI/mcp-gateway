package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcp-gateway/internal/accessauth"
	"mcp-gateway/internal/audit"
	"mcp-gateway/internal/config"
	"mcp-gateway/internal/policy"
	"mcp-gateway/internal/skills"
)

const (
	skillsExtension = "io.modelcontextprotocol/skills"
	methodSkillList = "skills/list"
	methodSkillGet  = "skills/get"
	methodReadFile  = "resources/read"
)

// completeResult carries the fields that protocol 2026-07-28 requires and the SDK
// adds only to its own results. Visibility differs per principal, so a shared
// cache must never keep these results; ttlMs 0 makes clients revalidate.
type completeResult struct {
	mcp.ResultBase
	ResultType string `json:"resultType"`
	TTLMs      int    `json:"ttlMs"`
	CacheScope string `json:"cacheScope"`
}

func privateResult() completeResult {
	return completeResult{ResultType: "complete", CacheScope: "private"}
}

type skillResource struct {
	URI    string `json:"uri"`
	Digest string `json:"digest"`
	Size   int    `json:"size"`
}
type skillEntry struct {
	URI         string          `json:"uri"`
	Frontmatter json.RawMessage `json:"frontmatter"`
	Resources   []skillResource `json:"resources"`
}
type skillListParams struct {
	mcp.ParamsBase
	Cursor string `json:"cursor,omitempty"`
}
type skillListResult struct {
	completeResult
	Skills []skillEntry `json:"skills"`
}
type skillGetParams struct {
	mcp.ParamsBase
	URI string `json:"uri"`
}
type skillGetResult struct {
	completeResult
	Skill skillEntry `json:"skill"`
}

func entryOf(s *skills.Skill) skillEntry {
	entry := skillEntry{URI: s.URI, Frontmatter: s.Frontmatter, Resources: make([]skillResource, 0, len(s.Files))}
	for _, f := range s.Files {
		entry.Resources = append(entry.Resources, skillResource{URI: f.URI, Digest: f.Digest, Size: f.Size})
	}
	return entry
}

// skillCapabilities keeps the SDK's default logging capability, which an explicit
// value would otherwise drop.
func skillCapabilities() *mcp.ServerCapabilities {
	caps := &mcp.ServerCapabilities{Logging: &mcp.LoggingCapabilities{}, Resources: &mcp.ResourceCapabilities{}}
	caps.AddExtension(skillsExtension, map[string]any{})
	return caps
}

type skillHeadersKey struct{}

// addSkills registers the Skills extension on one MCP server.
func (g *Gateway) addSkills(s *mcp.Server) error {
	// Custom method handlers do not receive request headers, which carry the client
	// credential on the native route.
	s.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, r mcp.Request) (mcp.Result, error) {
			if method == methodSkillList || method == methodSkillGet {
				if extra := r.GetExtra(); extra != nil {
					ctx = context.WithValue(ctx, skillHeadersKey{}, extra.Header)
				}
			}
			return next(ctx, method, r)
		}
	})
	if e := mcp.AddReceivingCustomMethod(s, methodSkillList, func(ctx context.Context, _ *mcp.ServerSession, p *skillListParams) (*skillListResult, error) {
		if p != nil && p.Cursor != "" { // the whole list always fits one page
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid cursor"}
		}
		c, principal, _, e := g.skillPrincipal(ctx, skillHeaders(ctx))
		if e != nil {
			return nil, e
		}
		out := &skillListResult{completeResult: privateResult(), Skills: []skillEntry{}}
		published := g.Skills.Current().Skills
		for i := range published {
			if policy.Skill(c, principal, published[i].Name) {
				out.Skills = append(out.Skills, entryOf(&published[i]))
			}
		}
		return out, nil
	}); e != nil {
		return e
	}
	if e := mcp.AddReceivingCustomMethod(s, methodSkillGet, func(ctx context.Context, _ *mcp.ServerSession, p *skillGetParams) (*skillGetResult, error) {
		uri := ""
		if p != nil {
			uri = p.URI
		}
		skill, _, e := g.skillFile(ctx, skillHeaders(ctx), methodSkillGet, uri)
		if e != nil {
			return nil, e
		}
		return &skillGetResult{completeResult: privateResult(), Skill: entryOf(skill)}, nil
	}); e != nil {
		return e
	}
	// The template is visible to every client, so it must not name any skill.
	s.AddResourceTemplate(&mcp.ResourceTemplate{Name: "skill-file", Description: "A file of a skill this client may use.", URITemplate: "skill://{+path}"}, func(ctx context.Context, r *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		var headers http.Header
		if r.Extra != nil {
			headers = r.Extra.Header
		}
		_, file, e := g.skillFile(ctx, headers, methodReadFile, r.Params.URI)
		if e != nil {
			return nil, e
		}
		contents := &mcp.ResourceContents{URI: file.URI, MIMEType: file.MIME}
		if utf8.Valid(file.Data) {
			contents.Text = string(file.Data)
		} else {
			contents.Blob = file.Data
		}
		return &mcp.ReadResourceResult{Cacheable: mcp.Cacheable{CacheScope: "private"}, Contents: []*mcp.ResourceContents{contents}}, nil
	})
	return nil
}

func skillHeaders(ctx context.Context) http.Header {
	h, _ := ctx.Value(skillHeadersKey{}).(http.Header)
	return h
}

// skillPrincipal resolves the caller against the current registry on every request.
func (g *Gateway) skillPrincipal(ctx context.Context, headers http.Header) (*config.Config, string, int64, error) {
	snapshot, e := g.snapshot(ctx)
	if e != nil {
		return nil, "", 0, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "configuration unavailable"}
	}
	principal, e := resolvePrincipal(ctx, snapshot.Config, headers)
	if e != nil {
		return nil, "", snapshot.Revision, &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: policy.ErrDenied.Error()}
	}
	return snapshot.Config, principal, snapshot.Revision, nil
}

// skillFile authorizes and finds one file. A forbidden skill, an unknown skill and
// an unknown file give the client the same answer; only the audit tells them apart.
func (g *Gateway) skillFile(ctx context.Context, headers http.Header, method, uri string) (skill *skills.Skill, file *skills.File, err error) {
	event := audit.Event{Kind: "skill", RequestID: audit.RequestID(), Auth: authKind(ctx, headers), Cause: method, Outcome: "denied", Decision: "deny"}
	defer func() { _ = g.Audit.Record(event) }()
	c, principal, revision, e := g.skillPrincipal(ctx, headers)
	event.Revision, event.Principal = revision, principal
	if e != nil {
		event.Reason = "authorization"
		return nil, nil, e
	}
	name, path, ok := skills.ParseURI(uri)
	if !ok {
		event.Reason = "invalid_uri" // the raw value is not recorded
		return nil, nil, mcp.ResourceNotFoundError(uri)
	}
	event.Target = uri
	if !policy.Skill(c, principal, name) {
		event.Reason = "not_granted"
		return nil, nil, mcp.ResourceNotFoundError(uri)
	}
	if skill, ok = g.Skills.Current().Get(name); ok {
		file, ok = skill.File(path)
	}
	// Only the skill's own address names it; its other files are not skills.
	if !ok || (method == methodSkillGet && path != skills.EntryFile) {
		event.Reason = "not_found"
		return nil, nil, mcp.ResourceNotFoundError(uri)
	}
	if method == toolReadSkill && !utf8.Valid(file.Data) {
		event.Reason = "not_text"
		return nil, nil, errSkillNotText
	}
	event.Outcome, event.Decision, event.Reason = "ok", "allow", "completed"
	return skill, file, nil
}

// authKind names the credential type for audit events.
func authKind(ctx context.Context, headers http.Header) string {
	if _, ok := ctx.Value(accessIdentityKey{}).(accessauth.Identity); ok {
		return "oauth"
	}
	if headers.Get("X-API-Key") != "" {
		return "api_key"
	}
	return "bearer"
}
