package code

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Module implements registry.Module for code semantics and project overview tools.
type Module struct {
	cfg      config.CodeConfig
	security config.SecurityConfig
	guard    *security.Guard
}

// New creates a new code analysis module.
func New(cfg config.CodeConfig, sec config.SecurityConfig, guard *security.Guard) *Module {
	return &Module{
		cfg:      cfg,
		security: sec,
		guard:    guard,
	}
}

// Name returns the module identifier.
func (m *Module) Name() string {
	return "code"
}

// Register attaches project_map, code_outline, and code_find_symbol to the MCP server.
func (m *Module) Register(s *mcp.Server) error {
	m.registerProjectMap(s)
	m.registerCodeOutline(s)
	m.registerCodeFindSymbol(s)
	m.registerCodeDeps(s)
	return nil
}

// Close releases resources held by the module.
func (m *Module) Close() error {
	return nil
}

var ignoredDirs = map[string]struct{}{
	".git":         {},
	"node_modules": {},
	"vendor":       {},
	".venv":        {},
	"venv":         {},
	"__pycache__":  {},
	"dist":         {},
	"build":        {},
	"target":       {},
	".next":        {},
	".cache":       {},
	"bin":          {},
	".idea":        {},
	".vscode":      {},
}

func isIgnoredDir(name string) bool {
	_, ok := ignoredDirs[name]
	return ok
}

var supportedCodeExts = map[string]struct{}{
	".go":      {},
	".ts":      {},
	".tsx":     {},
	".mts":     {},
	".cts":     {},
	".js":      {},
	".jsx":     {},
	".mjs":     {},
	".cjs":     {},
	".vue":     {},
	".py":      {},
	".rs":      {},
	".java":    {},
	".kt":      {},
	".cs":      {},
	".c":       {},
	".h":       {},
	".cpp":     {},
	".cc":      {},
	".cxx":     {},
	".hpp":     {},
	".rb":      {},
	".php":     {},
	".swift":   {},
	".scala":   {},
	".lua":     {},
	".sh":      {},
	".ps1":     {},
	".sql":     {},
	".proto":   {},
	".graphql": {},
}

func isSupportedCodeExt(ext string) bool {
	_, ok := supportedCodeExts[strings.ToLower(ext)]
	return ok
}

func (m *Module) readFileLimited(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%q is a directory, expected a file", path)
	}
	maxBytes := m.security.MaxFileBytes
	if maxBytes <= 0 {
		maxBytes = 10485760
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("file %q (%d bytes) exceeds max_file_bytes limit (%d bytes)", filepath.Base(path), info.Size(), maxBytes)
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file %q exceeds max_file_bytes limit (%d bytes)", filepath.Base(path), maxBytes)
	}
	return data, nil
}

func isBinaryContent(data []byte) bool {
	sample := data
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	return bytes.IndexByte(sample, 0) >= 0
}
