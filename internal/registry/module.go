package registry

import "github.com/modelcontextprotocol/go-sdk/mcp"

// Module represents a self-contained group of MCP tools registered on a server.
type Module interface {
	// Name returns the stable identifier for this module (e.g., "code", "git").
	Name() string
	// Register attaches this module's tools to the given MCP server.
	Register(s *mcp.Server) error
	// Close releases any resources held by the module during server shutdown.
	Close() error
}
