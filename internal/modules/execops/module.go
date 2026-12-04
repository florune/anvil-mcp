// Package execops runs programs for the model without a shell: arguments are
// passed as an array, output is decoded and bounded, and whole process trees
// are cleaned up on timeout.
package execops

import (
	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Module implements registry.Module for command execution.
type Module struct {
	cfg      config.ExecConfig
	security config.SecurityConfig
	guard    *security.Guard
	procs    *procRegistry
}

// New creates the exec module.
func New(cfg config.ExecConfig, sec config.SecurityConfig, guard *security.Guard) *Module {
	return &Module{cfg: cfg, security: sec, guard: guard, procs: &procRegistry{procs: map[string]*managedProc{}}}
}

// Name returns the module identifier.
func (m *Module) Name() string { return "exec" }

// Register attaches the exec tools.
func (m *Module) Register(s *mcp.Server) error {
	m.registerRunCommand(s)
	m.registerProcTools(s)
	m.registerDiagnose(s)
	return nil
}

// Close stops every background process started by proc_start.
func (m *Module) Close() error {
	m.procs.stopAll()
	return nil
}

func (m *Module) maxOutputBytes() int {
	if m.security.MaxOutputBytes > 0 {
		return m.security.MaxOutputBytes
	}
	return 49152
}
