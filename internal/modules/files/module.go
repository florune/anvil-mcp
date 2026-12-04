// Package files provides encoding-aware file reading, editing, writing and
// finding — replacements for PowerShell Get-Content / Set-Content / Out-File /
// Get-ChildItem that never silently change a file's encoding, BOM or line endings.
package files

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Module implements registry.Module for the file tools.
type Module struct {
	cfg      config.FilesConfig
	security config.SecurityConfig
	guard    *security.Guard
}

// New creates the files module.
func New(cfg config.FilesConfig, sec config.SecurityConfig, guard *security.Guard) *Module {
	return &Module{cfg: cfg, security: sec, guard: guard}
}

// Name returns the module identifier.
func (m *Module) Name() string { return "files" }

// Register attaches the file tools to the MCP server.
func (m *Module) Register(s *mcp.Server) error {
	m.registerFileRead(s)
	m.registerFileEdit(s)
	m.registerFileWrite(s)
	m.registerFileFind(s)
	m.registerFileOps(s)
	m.registerEncodingTool(s)
	return nil
}

// Close releases module resources.
func (m *Module) Close() error { return nil }

func (m *Module) maxFileBytes() int64 {
	if m.security.MaxFileBytes > 0 {
		return m.security.MaxFileBytes
	}
	return 10 << 20
}

func (m *Module) maxOutputBytes() int {
	if m.security.MaxOutputBytes > 0 {
		return m.security.MaxOutputBytes
	}
	return 49152
}

func (m *Module) maxReadLines() int {
	if m.cfg.MaxReadLines > 0 {
		return m.cfg.MaxReadLines
	}
	return 400
}

// readLimited reads a regular file, enforcing max_file_bytes.
func (m *Module) readLimited(path string) ([]byte, os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if info.IsDir() {
		return nil, info, errIsDir
	}
	if limit := m.maxFileBytes(); info.Size() > limit {
		return nil, info, fmt.Errorf("file is %d bytes, larger than max_file_bytes (%d)", info.Size(), limit)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, info, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, m.maxFileBytes()+1))
	return data, info, err
}

var errIsDir = fmt.Errorf("path is a directory")

func shortSHA(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:12]
}

// docToolHint points at the right tool for formats that are not plain text.
func docToolHint(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".xlsx", ".xlsm", ".csv", ".tsv":
		return "use table_inspect for spreadsheets"
	case ".docx", ".pdf", ".zip":
		return "use doc_extract for Word/PDF/ZIP files"
	case ".png", ".jpg", ".jpeg", ".gif", ".bmp", ".webp", ".ico":
		return "this is an image; it cannot be read as text"
	case ".exe", ".dll", ".so", ".dylib", ".obj", ".o", ".a", ".lib", ".pdb":
		return "this is a compiled binary; it cannot be read as text"
	}
	return ""
}

var ignoredDirs = map[string]bool{
	".git": true, "node_modules": true, "vendor": true, ".venv": true, "venv": true,
	"__pycache__": true, "dist": true, "build": true, "target": true, ".next": true,
	".nuxt": true, ".cache": true, "bin": true, "obj": true, ".idea": true, ".vs": true,
	".gradle": true, "coverage": true, ".pytest_cache": true, ".mypy_cache": true,
}
