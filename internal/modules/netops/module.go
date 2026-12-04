package netops

import (
	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Module implements registry.Module for outbound HTTP probing and diagnostics.
type Module struct {
	cfg      config.NetConfig
	security config.SecurityConfig
	guard    *security.Guard
}

// New creates a new network diagnostics module.
func New(cfg config.NetConfig, sec config.SecurityConfig, guard *security.Guard) *Module {
	return &Module{
		cfg:      cfg,
		security: sec,
		guard:    guard,
	}
}

// Name returns the module identifier.
func (m *Module) Name() string {
	return "net"
}

// Register attaches http_request to the MCP server.
func (m *Module) Register(s *mcp.Server) error {
	m.registerHTTPRequest(s)
	return nil
}

// Close releases any resources held by the module.
func (m *Module) Close() error {
	return nil
}

func (m *Module) maxOutputBytes() int {
	if m.security.MaxOutputBytes > 0 {
		return m.security.MaxOutputBytes
	}
	return 49152
}
