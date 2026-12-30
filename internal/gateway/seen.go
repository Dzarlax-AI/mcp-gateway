package gateway

import "sync"

// SeenClients remembers which principals sent an authenticated MCP request since
// this process started. It holds principal IDs only and is never persisted.
type SeenClients struct{ ids sync.Map }

func (s *SeenClients) mark(id string) {
	if s != nil {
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
