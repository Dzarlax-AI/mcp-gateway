package policy

import "mcp-gateway/internal/config"

// UsableTools counts the tools a principal can use under the given registry.
func UsableTools(c *config.Config, principal string) int {
	n := 0
	for id, server := range c.Servers {
		for tool := range server.Tools {
			if _, e := Grant(c, principal, id, tool); e == nil {
				n++
			}
		}
	}
	return n
}
