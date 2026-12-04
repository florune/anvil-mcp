package search

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/fsutil"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Module implements registry.Module for concurrent text search and safe batch replacement.
type Module struct {
	cfg      config.SearchConfig
	security config.SecurityConfig
	guard    *security.Guard
}

// New creates a new search and batch replace module.
func New(cfg config.SearchConfig, sec config.SecurityConfig, guard *security.Guard) *Module {
	return &Module{
		cfg:      cfg,
		security: sec,
		guard:    guard,
	}
}

// Name returns the module identifier.
func (m *Module) Name() string {
	return "search"
}

// Register attaches fast_search and batch_replace to the MCP server.
func (m *Module) Register(s *mcp.Server) error {
	m.registerFastSearch(s)
	m.registerBatchReplace(s)
	return nil
}

// Close releases any resources held by the module.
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

func (m *Module) readFileLimited(filePath string) ([]byte, os.FileInfo, error) {
	info, err := os.Stat(filePath)
	if err != nil {
		return nil, nil, err
	}
	if info.IsDir() {
		return nil, nil, fmt.Errorf("%q is a directory", filePath)
	}
	limit := m.maxFileBytes()
	if info.Size() > limit {
		return nil, nil, fmt.Errorf("file %q exceeds max_file_bytes (%d)", filepath.Base(filePath), limit)
	}

	f, err := os.Open(filePath)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(data)) > limit {
		return nil, nil, fmt.Errorf("file %q exceeds max_file_bytes (%d)", filepath.Base(filePath), limit)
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

// parseGlobPatterns parses comma-separated glob patterns (e.g. "*.go,*.ts") and validates syntax.
func parseGlobPatterns(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	patterns := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
		if p == "" {
			continue
		}
		if _, err := path.Match(p, "test"); err != nil {
			return nil, fmt.Errorf("invalid glob pattern %q: %w", p, err)
		}
		patterns = append(patterns, p)
	}
	return patterns, nil
}

func matchGlobs(baseName, relSlash string, patterns []string) bool {
	if len(patterns) == 0 {
		return true
	}
	baseLower := strings.ToLower(baseName)
	relLower := strings.ToLower(relSlash)
	for _, pat := range patterns {
		patLower := strings.ToLower(pat)
		if strings.ContainsRune(patLower, '/') {
			if ok, _ := path.Match(patLower, relLower); ok {
				return true
			}
		} else {
			if ok, _ := path.Match(patLower, baseLower); ok {
				return true
			}
		}
	}
	return false
}

func atomicWriteFile(target string, data []byte, perm os.FileMode) error {
	return fsutil.AtomicWrite(target, data, perm)
}
