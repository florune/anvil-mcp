package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadExampleConfig(t *testing.T) {
	examplePath := filepath.Join("..", "..", "config.example.yaml")
	cfg, err := Load(examplePath)
	if err != nil {
		t.Fatalf("Load(%q) failed: %v", examplePath, err)
	}

	if cfg.Server.Name != "anvil-mcp" {
		t.Errorf("Server.Name = %q, want anvil-mcp", cfg.Server.Name)
	}
	// The example config no longer pins a version; the binary's build version is used.
	if cfg.Server.Version != "" {
		t.Errorf("Server.Version = %q, want empty", cfg.Server.Version)
	}
	if cfg.Server.Profile != "full" {
		t.Errorf("Server.Profile = %q, want full", cfg.Server.Profile)
	}
	if cfg.Security.MaxOutputBytes != 49152 {
		t.Errorf("Security.MaxOutputBytes = %d, want 49152", cfg.Security.MaxOutputBytes)
	}
	if cfg.Security.MaxFileBytes != 10485760 {
		t.Errorf("Security.MaxFileBytes = %d, want 10485760", cfg.Security.MaxFileBytes)
	}
	if len(cfg.Security.AllowedRoots) != 1 || !strings.HasSuffix(cfg.Security.AllowedRoots[0], "workspace") {
		t.Errorf("Security.AllowedRoots = %v, want single path ending with workspace", cfg.Security.AllowedRoots)
	}
	if !cfg.Code.Enabled || cfg.Code.MaxTreeEntries != 300 || cfg.Code.MaxSymbolHits != 100 {
		t.Errorf("Code config unexpected: %+v", cfg.Code)
	}
	if !cfg.Structured.Enabled || cfg.Structured.MaxTableRows != 100 || cfg.Structured.MaxDocBytes != 49152 || cfg.Structured.MaxZipEntries != 200 {
		t.Errorf("Structured config unexpected: %+v", cfg.Structured)
	}
	if !cfg.Search.Enabled || cfg.Search.MaxMatches != 100 || cfg.Search.DefaultContextLines != 2 || cfg.Search.MaxReplaceFiles != 100 {
		t.Errorf("Search config unexpected: %+v", cfg.Search)
	}
	if !cfg.Git.Enabled || cfg.Git.DefaultLogCount != 10 || cfg.Git.MaxWorkspaceRepos != 100 {
		t.Errorf("Git config unexpected: %+v", cfg.Git)
	}
	if !cfg.Net.Enabled || cfg.Net.TimeoutSeconds != 15 || cfg.Net.MaxResponseBytes != 32768 {
		t.Errorf("Net config unexpected: %+v", cfg.Net)
	}
	if !cfg.WinOps.Enabled {
		t.Errorf("WinOps.Enabled = false, want true")
	}
}

func TestLoadPrecedenceAndZeroConfig(t *testing.T) {
	tmp := t.TempDir()
	cwd := filepath.Join(tmp, "cwd")
	exeDir := filepath.Join(tmp, "exe")
	explicitDir := filepath.Join(tmp, "explicit")
	envDir := filepath.Join(tmp, "env")
	for _, d := range []string{cwd, exeDir, explicitDir, envDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Zero-config fallback: no files anywhere -> defaults with cwd as allowed root.
	cfg, err := loadWithContext("", "", cwd, exeDir)
	if err != nil {
		t.Fatalf("zero-config load failed: %v", err)
	}
	if cfg.ConfigPath != "" {
		t.Errorf("ConfigPath = %q, want empty", cfg.ConfigPath)
	}
	if len(cfg.Security.AllowedRoots) != 1 || cfg.Security.AllowedRoots[0] != filepath.Clean(cwd) {
		t.Errorf("AllowedRoots = %v, want [%s]", cfg.Security.AllowedRoots, cwd)
	}

	// 2. <exe_dir>/config.yaml picked up when ./config.yaml absent.
	exeCfgPath := filepath.Join(exeDir, "config.yaml")
	if err := os.WriteFile(exeCfgPath, []byte("server:\n  name: from-exe\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = loadWithContext("", "", cwd, exeDir)
	if err != nil {
		t.Fatalf("exe config load failed: %v", err)
	}
	if cfg.Server.Name != "from-exe" || cfg.ConfigPath != exeCfgPath {
		t.Errorf("got name=%q path=%q, want from-exe and %q", cfg.Server.Name, cfg.ConfigPath, exeCfgPath)
	}

	// 3. ./config.yaml beats <exe_dir>/config.yaml.
	cwdCfgPath := filepath.Join(cwd, "config.yaml")
	if err := os.WriteFile(cwdCfgPath, []byte("server:\n  name: from-cwd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = loadWithContext("", "", cwd, exeDir)
	if err != nil {
		t.Fatalf("cwd config load failed: %v", err)
	}
	if cfg.Server.Name != "from-cwd" || cfg.ConfigPath != cwdCfgPath {
		t.Errorf("got name=%q path=%q, want from-cwd and %q", cfg.Server.Name, cfg.ConfigPath, cwdCfgPath)
	}

	// 4. ANVIL_MCP_CONFIG beats ./config.yaml.
	envCfgPath := filepath.Join(envDir, "custom.yaml")
	if err := os.WriteFile(envCfgPath, []byte("server:\n  name: from-env\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = loadWithContext("", envCfgPath, cwd, exeDir)
	if err != nil {
		t.Fatalf("env config load failed: %v", err)
	}
	if cfg.Server.Name != "from-env" || cfg.ConfigPath != envCfgPath {
		t.Errorf("got name=%q path=%q, want from-env and %q", cfg.Server.Name, cfg.ConfigPath, envCfgPath)
	}

	// 5. Explicit -config beats ANVIL_MCP_CONFIG.
	explicitCfgPath := filepath.Join(explicitDir, "flag.yaml")
	if err := os.WriteFile(explicitCfgPath, []byte("server:\n  name: from-flag\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err = loadWithContext(explicitCfgPath, envCfgPath, cwd, exeDir)
	if err != nil {
		t.Fatalf("explicit config load failed: %v", err)
	}
	if cfg.Server.Name != "from-flag" || cfg.ConfigPath != explicitCfgPath {
		t.Errorf("got name=%q path=%q, want from-flag and %q", cfg.Server.Name, cfg.ConfigPath, explicitCfgPath)
	}
}

func TestExplicitMissingConfigErrors(t *testing.T) {
	tmp := t.TempDir()
	missing := filepath.Join(tmp, "does-not-exist.yaml")

	if _, err := loadWithContext(missing, "", tmp, tmp); err == nil {
		t.Fatal("expected error for missing explicit -config file")
	}
	if _, err := loadWithContext("", missing, tmp, tmp); err == nil {
		t.Fatal("expected error for missing ANVIL_MCP_CONFIG file")
	}
}

func TestPartialYAMLAndDefaults(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "partial.yaml")
	yamlData := `
security:
  max_output_bytes: -5
search:
  default_context_lines: 0
winops:
  enabled: false
net:
  enabled: false
  timeout_seconds: 0
`
	if err := os.WriteFile(cfgPath, []byte(yamlData), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := loadWithContext(cfgPath, "", tmp, "")
	if err != nil {
		t.Fatalf("load partial config failed: %v", err)
	}

	if cfg.Security.MaxOutputBytes != Default().Security.MaxOutputBytes {
		t.Errorf("MaxOutputBytes = %d, want default %d", cfg.Security.MaxOutputBytes, Default().Security.MaxOutputBytes)
	}
	if cfg.Search.DefaultContextLines != 0 {
		t.Errorf("DefaultContextLines = %d, want 0", cfg.Search.DefaultContextLines)
	}
	if !cfg.Code.Enabled {
		t.Errorf("omitted Code.Enabled should remain true")
	}
	if cfg.WinOps.Enabled {
		t.Errorf("WinOps.Enabled = true, want false")
	}
	if cfg.Net.Enabled {
		t.Errorf("Net.Enabled = true, want false")
	}
	if cfg.Net.TimeoutSeconds != Default().Net.TimeoutSeconds {
		t.Errorf("Net.TimeoutSeconds = %d, want default %d", cfg.Net.TimeoutSeconds, Default().Net.TimeoutSeconds)
	}
}

func TestEnvAndTildeExpansion(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANVIL_TEST_ROOT", tmp)
	t.Setenv("ANVIL_TEST_NAME", "custom-anvil")

	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("cannot resolve UserHomeDir: %v", err)
	}

	cfgPath := filepath.Join(tmp, "expand.yaml")
	yamlData := `
server:
  name: "${ANVIL_TEST_NAME}"
  version: "${ANVIL_UNSET_VER:-9.9.9}"
security:
  allowed_roots:
    - "${ANVIL_TEST_ROOT}/sub"
    - "~/projects"
    - "~"
    - "./rel"
`
	if err := os.WriteFile(cfgPath, []byte(yamlData), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := loadWithContext(cfgPath, "", filepath.Join(tmp, "other-cwd"), "")
	if err != nil {
		t.Fatalf("load expand config failed: %v", err)
	}

	if cfg.Server.Name != "custom-anvil" {
		t.Errorf("Server.Name = %q, want custom-anvil", cfg.Server.Name)
	}
	if cfg.Server.Version != "9.9.9" {
		t.Errorf("Server.Version = %q, want 9.9.9", cfg.Server.Version)
	}

	wantRoots := []string{
		filepath.Clean(filepath.Join(tmp, "sub")),
		filepath.Clean(filepath.Join(home, "projects")),
		filepath.Clean(home),
		filepath.Clean(filepath.Join(tmp, "rel")), // relative to config dir, not other-cwd
	}
	if len(cfg.Security.AllowedRoots) != len(wantRoots) {
		t.Fatalf("AllowedRoots = %v, want %v", cfg.Security.AllowedRoots, wantRoots)
	}
	for i := range wantRoots {
		if cfg.Security.AllowedRoots[i] != wantRoots[i] {
			t.Errorf("AllowedRoots[%d] = %q, want %q", i, cfg.Security.AllowedRoots[i], wantRoots[i])
		}
	}
}

func TestApplyRootsOverride(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("ANVIL_OVERRIDE_DIR", filepath.Join(tmp, "envdir"))

	cfg := Default()
	if err := cfg.applyRootsOverrideWithBase("${ANVIL_OVERRIDE_DIR}, ./local , ", tmp); err != nil {
		t.Fatalf("applyRootsOverrideWithBase failed: %v", err)
	}

	want := []string{
		filepath.Clean(filepath.Join(tmp, "envdir")),
		filepath.Clean(filepath.Join(tmp, "local")),
	}
	if len(cfg.Security.AllowedRoots) != len(want) {
		t.Fatalf("got %v, want %v", cfg.Security.AllowedRoots, want)
	}
	for i := range want {
		if cfg.Security.AllowedRoots[i] != want[i] {
			t.Errorf("root[%d] = %q, want %q", i, cfg.Security.AllowedRoots[i], want[i])
		}
	}

	if err := cfg.applyRootsOverrideWithBase(" , , ", tmp); err == nil {
		t.Error("expected error for empty roots override")
	}
}

func TestInvalidYAML(t *testing.T) {
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "bad.yaml")
	if err := os.WriteFile(cfgPath, []byte("server:\n  name: [unclosed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadWithContext(cfgPath, "", tmp, ""); err == nil {
		t.Fatal("expected parse error for invalid YAML")
	}
}
