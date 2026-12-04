package structured

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Module implements registry.Module for structured config files, tabular data, and documents.
type Module struct {
	cfg      config.StructuredConfig
	security config.SecurityConfig
	guard    *security.Guard
}

// New creates a new structured data and document extraction module.
func New(cfg config.StructuredConfig, sec config.SecurityConfig, guard *security.Guard) *Module {
	return &Module{
		cfg:      cfg,
		security: sec,
		guard:    guard,
	}
}

// Name returns the module identifier.
func (m *Module) Name() string {
	return "structured"
}

// Register attaches struct_query, struct_patch, table_inspect, and doc_extract to the MCP server.
func (m *Module) Register(s *mcp.Server) error {
	m.registerStructQuery(s)
	m.registerStructPatch(s)
	m.registerTableInspect(s)
	m.registerDocExtract(s)
	return nil
}

// Close releases any resources held by the module.
func (m *Module) Close() error {
	return nil
}

func (m *Module) maxFileBytes() int64 {
	if m.security.MaxFileBytes > 0 {
		return m.security.MaxFileBytes
	}
	return 10485760
}

func (m *Module) maxOutputBytes() int {
	if m.security.MaxOutputBytes > 0 {
		return m.security.MaxOutputBytes
	}
	return 49152
}

func (m *Module) readFileLimited(path string) ([]byte, os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if info.IsDir() {
		return nil, nil, fmt.Errorf("%q is a directory, expected a file", path)
	}
	limit := m.maxFileBytes()
	if info.Size() > limit {
		return nil, nil, fmt.Errorf("file %q (%d bytes) exceeds max_file_bytes limit (%d bytes)", filepath.Base(path), info.Size(), limit)
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(data)) > limit {
		return nil, nil, fmt.Errorf("file %q exceeds max_file_bytes limit (%d bytes)", filepath.Base(path), limit)
	}
	return data, info, nil
}

func isBinaryContent(data []byte) bool {
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	return bytes.IndexByte(sample, 0) >= 0
}
