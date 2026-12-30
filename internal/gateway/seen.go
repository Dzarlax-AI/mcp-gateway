package gateway

import (
	"sync"

	"mcp-gateway/internal/config"
	"mcp-gateway/internal/policy"
)

// SeenClients remembers which principals sent an authenticated MCP request since
// this process started, while they could use at least one tool. It holds principal IDs only and is never persisted.
type SeenClients struct{ ids sync.Map }

func (s *SeenClients) mark(c *config.Config, id string) {
	if s != nil && !s.Has(id) && policy.UsableTools(c, id) > 0 {
		s.ids.Store(id, struct{}{})
	}
}

// Has reports whether the principal was seen. A nil receiver has seen nobody.
func (s *SeenClients) Has(id string) bool {
	if s == nil {
		return false
	}
	_, ok := s.ids.Load(id)
	return ok
}
