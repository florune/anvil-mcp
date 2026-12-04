package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// EnvConfigPath is the environment variable used to specify a config file path.
	EnvConfigPath = "ANVIL_MCP_CONFIG"
)

// Config holds the complete runtime configuration for anvil-mcp.
type Config struct {
	Server     ServerConfig     `yaml:"server"`
	Security   SecurityConfig   `yaml:"security"`
	Files      FilesConfig      `yaml:"files"`
	Exec       ExecConfig       `yaml:"exec"`
	Code       CodeConfig       `yaml:"code"`
	Structured StructuredConfig `yaml:"structured"`
	Search     SearchConfig     `yaml:"search"`
	Git        GitConfig        `yaml:"git"`
	Net        NetConfig        `yaml:"net"`
	WinOps     WinOpsConfig     `yaml:"winops"`

	// ConfigPath records the resolved path of the loaded config file,
	// or empty string when built-in defaults were used.
	ConfigPath string `yaml:"-"`
}

// ServerConfig configures MCP server identity metadata.
type ServerConfig struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
	// Profile limits which tools are exposed: minimal, dev or full (default).
	Profile string `yaml:"profile"`
	// DisabledTools hides individual tools regardless of profile.
	DisabledTools []string `yaml:"disabled_tools"`
}

// SecurityConfig configures filesystem sandboxing and global payload limits.
type SecurityConfig struct {
	AllowedRoots []string `yaml:"allowed_roots"`
	// WorkspaceRoot is the directory relative tool paths resolve against.
	// Empty means: the server's working directory if it is inside an allowed
	// root (MCP clients usually start servers in the project directory),
	// otherwise the first allowed root.
	WorkspaceRoot  string `yaml:"workspace_root"`
	MaxOutputBytes int    `yaml:"max_output_bytes"`
	MaxFileBytes   int64  `yaml:"max_file_bytes"`
}

// FilesConfig configures file_read / file_edit / file_write / file_find.
type FilesConfig struct {
	Enabled bool `yaml:"enabled"`
	// MaxReadLines is the default number of lines file_read returns per file.
	MaxReadLines int `yaml:"max_read_lines"`
	// MaxFindResults is the default result cap for file_find.
	MaxFindResults int `yaml:"max_find_results"`
}

// ExecConfig configures run_command and background process tools. Disabled by
// default because it executes programs; enable it explicitly.
type ExecConfig struct {
	Enabled bool `yaml:"enabled"`
	// Allow lists program names (without extension) that may be executed;
	// "*" allows any program found on PATH or by absolute path.
	Allow []string `yaml:"allow"`
	// AllowShell permits shell: pwsh/powershell/cmd scripts (pipes, redirection).
	AllowShell            bool `yaml:"allow_shell"`
	DefaultTimeoutSeconds int  `yaml:"default_timeout_seconds"`
	MaxTimeoutSeconds     int  `yaml:"max_timeout_seconds"`
	// MaxOutputBytes caps stdout+stderr returned per call (head and tail are kept).
	MaxOutputBytes int `yaml:"max_output_bytes"`
}

// DefaultExecAllow is the default program allowlist for run_command.
var DefaultExecAllow = []string{
	"git", "go", "gofmt", "node", "npm", "npx", "pnpm", "yarn", "bun", "deno", "tsc", "eslint", "prettier", "vite", "vitest", "jest",
	"python", "python3", "py", "pip", "pip3", "uv", "pytest", "ruff",
	"dotnet", "msbuild", "nuget", "java", "javac", "mvn", "gradle", "kotlinc",
	"cargo", "rustc", "rustup", "make", "cmake", "ninja", "gcc", "g++", "clang", "cl",
	"docker", "kubectl", "helm", "curl", "where", "whoami", "hostname", "ipconfig", "ping", "nslookup", "tasklist", "systeminfo",
}

// CodeConfig configures code navigation and analysis tools.
type CodeConfig struct {
	Enabled        bool `yaml:"enabled"`
	MaxTreeEntries int  `yaml:"max_tree_entries"`
	MaxSymbolHits  int  `yaml:"max_symbol_hits"`
}

// StructuredConfig configures structured data, document, and archive tools.
type StructuredConfig struct {
	Enabled       bool `yaml:"enabled"`
	MaxTableRows  int  `yaml:"max_table_rows"`
	MaxDocBytes   int  `yaml:"max_doc_bytes"`
	MaxZipEntries int  `yaml:"max_zip_entries"`
}

// SearchConfig configures text search and batch replacement tools.
type SearchConfig struct {
	Enabled             bool `yaml:"enabled"`
	MaxMatches          int  `yaml:"max_matches"`
	DefaultContextLines int  `yaml:"default_context_lines"`
	MaxReplaceFiles     int  `yaml:"max_replace_files"`
}

// GitConfig configures git inspection tools.
type GitConfig struct {
	Enabled           bool `yaml:"enabled"`
	DefaultLogCount   int  `yaml:"default_log_count"`
	MaxWorkspaceRepos int  `yaml:"max_workspace_repos"`
}

// NetConfig configures outbound HTTP and network diagnostic tools.
type NetConfig struct {
	Enabled          bool `yaml:"enabled"`
	TimeoutSeconds   int  `yaml:"timeout_seconds"`
	MaxResponseBytes int  `yaml:"max_response_bytes"`
	// AllowHosts lists hosts http_request may reach besides loopback and
	// private-network addresses (always allowed). Supports "*.example.com";
	// "*" allows every host.
	AllowHosts []string `yaml:"allow_hosts"`
}

// WinOpsConfig configures Windows developer environment tools.
type WinOpsConfig struct {
	Enabled bool `yaml:"enabled"`
}

// Default returns a Config populated with sensible built-in defaults.
func Default() *Config {
	return &Config{
		Server: ServerConfig{
			Name:    "anvil-mcp",
			Profile: "full",
		},
		Security: SecurityConfig{
			AllowedRoots:   nil,
			MaxOutputBytes: 49152,
			MaxFileBytes:   10485760,
		},
		Files: FilesConfig{
			Enabled:        true,
			MaxReadLines:   400,
			MaxFindResults: 100,
		},
		Exec: ExecConfig{
			Enabled:               false,
			Allow:                 append([]string(nil), DefaultExecAllow...),
			DefaultTimeoutSeconds: 60,
			MaxTimeoutSeconds:     600,
			MaxOutputBytes:        24576,
		},
		Code: CodeConfig{
			Enabled:        true,
			MaxTreeEntries: 300,
			MaxSymbolHits:  100,
		},
		Structured: StructuredConfig{
			Enabled:       true,
			MaxTableRows:  100,
			MaxDocBytes:   49152,
			MaxZipEntries: 200,
		},
		Search: SearchConfig{
			Enabled:             true,
			MaxMatches:          100,
			DefaultContextLines: 2,
			MaxReplaceFiles:     100,
		},
		Git: GitConfig{
			Enabled:           true,
			DefaultLogCount:   10,
			MaxWorkspaceRepos: 100,
		},
		Net: NetConfig{
			Enabled:          true,
			TimeoutSeconds:   15,
			MaxResponseBytes: 32768,
		},
		WinOps: WinOpsConfig{
			Enabled: true,
		},
	}
}

// Load loads configuration using the standard precedence order:
//  1. explicitPath (e.g., from -config flag)
//  2. ANVIL_MCP_CONFIG environment variable
//  3. ./config.yaml (relative to current working directory)
//  4. <exe_dir>/config.yaml (adjacent to the anvil-mcp binary)
//  5. Built-in defaults with CWD as allowed_roots
func Load(explicitPath string) (*Config, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("get working directory: %w", err)
	}

	var exeDir string
	if exePath, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exePath)
	}

	return loadWithContext(explicitPath, os.Getenv(EnvConfigPath), cwd, exeDir)
}

func loadWithContext(explicitPath, envPath, cwd, exeDir string) (*Config, error) {
	cfg := Default()

	var chosenPath string
	var mustExist bool

	switch {
	case strings.TrimSpace(explicitPath) != "":
		chosenPath = strings.TrimSpace(explicitPath)
		mustExist = true
	case strings.TrimSpace(envPath) != "":
		chosenPath = strings.TrimSpace(envPath)
		mustExist = true
	default:
		candidates := []string{filepath.Join(cwd, "config.yaml")}
		if exeDir != "" {
			exeCandidate := filepath.Join(exeDir, "config.yaml")
			if !sameCleanPath(exeCandidate, candidates[0]) {
				candidates = append(candidates, exeCandidate)
			}
		}
		for _, cand := range candidates {
			info, err := os.Stat(cand)
			if err == nil && !info.IsDir() {
				chosenPath = cand
				break
			}
		}
	}

	baseDir := cwd
	if chosenPath != "" {
		expanded, err := expandPath(chosenPath)
		if err != nil {
			return nil, fmt.Errorf("expand config path %q: %w", chosenPath, err)
		}
		if !filepath.IsAbs(expanded) {
			expanded = filepath.Join(cwd, expanded)
		}
		expanded = filepath.Clean(expanded)

		data, err := os.ReadFile(expanded)
		if err != nil {
			if mustExist || !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("read config %q: %w", expanded, err)
			}
		} else {
			if err := yaml.Unmarshal(data, cfg); err != nil {
				return nil, fmt.Errorf("parse config %q: %w", expanded, err)
			}
			cfg.ConfigPath = expanded
			baseDir = filepath.Dir(expanded)
		}
	}

	if err := cfg.finalize(baseDir, cwd); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ApplyRootsOverride parses a comma-separated list of roots (e.g., from -roots),
// expands ~ and ${ENV}, resolves relative paths against CWD, and replaces Security.AllowedRoots.
func (c *Config) ApplyRootsOverride(raw string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("get working directory: %w", err)
	}
	return c.applyRootsOverrideWithBase(raw, cwd)
}

func (c *Config) applyRootsOverrideWithBase(raw, baseDir string) error {
	parts := strings.Split(raw, ",")
	roots := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		resolved, err := resolveConfigPath(p, baseDir)
		if err != nil {
			return fmt.Errorf("resolve root override %q: %w", p, err)
		}
		roots = append(roots, resolved)
	}
	if len(roots) == 0 {
		return errors.New("roots override contained no non-empty paths")
	}
	c.Security.AllowedRoots = roots
	return nil
}

func (c *Config) finalize(baseDir, cwd string) error {
	def := Default()

	c.Server.Name = strings.TrimSpace(expandEnvVars(c.Server.Name))
	if c.Server.Name == "" {
		c.Server.Name = def.Server.Name
	}
	c.Server.Version = strings.TrimSpace(expandEnvVars(c.Server.Version))
	if c.Server.Version == "" {
		c.Server.Version = def.Server.Version
	}
	c.Server.Profile = strings.ToLower(strings.TrimSpace(c.Server.Profile))
	switch c.Server.Profile {
	case "":
		c.Server.Profile = def.Server.Profile
	case "minimal", "dev", "full":
	default:
		return fmt.Errorf("invalid server.profile %q (valid: minimal, dev, full)", c.Server.Profile)
	}

	if c.Security.MaxOutputBytes <= 0 {
		c.Security.MaxOutputBytes = def.Security.MaxOutputBytes
	}
	if c.Security.MaxFileBytes <= 0 {
		c.Security.MaxFileBytes = def.Security.MaxFileBytes
	}

	resolvedRoots := make([]string, 0, len(c.Security.AllowedRoots))
	for _, r := range c.Security.AllowedRoots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		resolved, err := resolveConfigPath(r, baseDir)
		if err != nil {
			return fmt.Errorf("resolve allowed_root %q: %w", r, err)
		}
		resolvedRoots = append(resolvedRoots, resolved)
	}
	if len(resolvedRoots) == 0 {
		resolvedRoots = []string{filepath.Clean(cwd)}
	}
	c.Security.AllowedRoots = resolvedRoots

	if ws := strings.TrimSpace(c.Security.WorkspaceRoot); ws != "" {
		resolved, err := resolveConfigPath(ws, baseDir)
		if err != nil {
			return fmt.Errorf("resolve workspace_root %q: %w", ws, err)
		}
		c.Security.WorkspaceRoot = resolved
	}

	if c.Files.MaxReadLines <= 0 {
		c.Files.MaxReadLines = def.Files.MaxReadLines
	}
	if c.Files.MaxFindResults <= 0 {
		c.Files.MaxFindResults = def.Files.MaxFindResults
	}
	if len(c.Exec.Allow) == 0 {
		c.Exec.Allow = append([]string(nil), DefaultExecAllow...)
	}
	if c.Exec.DefaultTimeoutSeconds <= 0 {
		c.Exec.DefaultTimeoutSeconds = def.Exec.DefaultTimeoutSeconds
	}
	if c.Exec.MaxTimeoutSeconds <= 0 {
		c.Exec.MaxTimeoutSeconds = def.Exec.MaxTimeoutSeconds
	}
	if c.Exec.MaxOutputBytes <= 0 {
		c.Exec.MaxOutputBytes = def.Exec.MaxOutputBytes
	}
	if c.Code.MaxTreeEntries <= 0 {
		c.Code.MaxTreeEntries = def.Code.MaxTreeEntries
	}
	if c.Code.MaxSymbolHits <= 0 {
		c.Code.MaxSymbolHits = def.Code.MaxSymbolHits
	}

	if c.Structured.MaxTableRows <= 0 {
		c.Structured.MaxTableRows = def.Structured.MaxTableRows
	}
	if c.Structured.MaxDocBytes <= 0 {
		c.Structured.MaxDocBytes = def.Structured.MaxDocBytes
	}
	if c.Structured.MaxZipEntries <= 0 {
		c.Structured.MaxZipEntries = def.Structured.MaxZipEntries
	}

	if c.Search.MaxMatches <= 0 {
		c.Search.MaxMatches = def.Search.MaxMatches
	}
	if c.Search.DefaultContextLines < 0 {
		c.Search.DefaultContextLines = def.Search.DefaultContextLines
	}
	if c.Search.MaxReplaceFiles <= 0 {
		c.Search.MaxReplaceFiles = def.Search.MaxReplaceFiles
	}

	if c.Git.DefaultLogCount <= 0 {
		c.Git.DefaultLogCount = def.Git.DefaultLogCount
	}
	if c.Git.MaxWorkspaceRepos <= 0 {
		c.Git.MaxWorkspaceRepos = def.Git.MaxWorkspaceRepos
	}

	if c.Net.TimeoutSeconds <= 0 {
		c.Net.TimeoutSeconds = def.Net.TimeoutSeconds
	}
	if c.Net.MaxResponseBytes <= 0 {
		c.Net.MaxResponseBytes = def.Net.MaxResponseBytes
	}

	return nil
}

func resolveConfigPath(raw, baseDir string) (string, error) {
	expanded, err := expandPath(raw)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(expanded) {
		expanded = filepath.Join(baseDir, expanded)
	}
	return filepath.Clean(expanded), nil
}

// expandPath expands ${ENV} references first, then leading ~ home references.
func expandPath(raw string) (string, error) {
	s := expandEnvVars(raw)
	return expandHome(s)
}

// expandEnvVars expands ${VAR} and ${VAR:-default} references using process environment variables.
// Unbraced $ characters are preserved literally to avoid mangling Windows paths or regex patterns.
func expandEnvVars(s string) string {
	if !strings.Contains(s, "${") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if i+1 < len(s) && s[i] == '$' && s[i+1] == '{' {
			end := strings.IndexByte(s[i+2:], '}')
			if end >= 0 {
				expr := s[i+2 : i+2+end]
				if idx := strings.Index(expr, ":-"); idx >= 0 {
					name := expr[:idx]
					fallback := expr[idx+2:]
					if val, ok := os.LookupEnv(name); ok && val != "" {
						b.WriteString(val)
					} else {
						b.WriteString(fallback)
					}
				} else {
					if val, ok := os.LookupEnv(expr); ok {
						b.WriteString(val)
					}
				}
				i = i + 2 + end + 1
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// expandHome expands a leading ~, ~/, or ~\ to the current user's home directory.
func expandHome(s string) (string, error) {
	if s == "~" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve user home dir: %w", err)
		}
		return home, nil
	}
	if strings.HasPrefix(s, "~/") || strings.HasPrefix(s, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve user home dir: %w", err)
		}
		return filepath.Join(home, s[2:]), nil
	}
	return s, nil
}

func sameCleanPath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}
