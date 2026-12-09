package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/modules/code"
	"github.com/florune/anvil-mcp/internal/modules/execops"
	"github.com/florune/anvil-mcp/internal/modules/files"
	"github.com/florune/anvil-mcp/internal/modules/gitops"
	"github.com/florune/anvil-mcp/internal/modules/netops"
	"github.com/florune/anvil-mcp/internal/modules/search"
	"github.com/florune/anvil-mcp/internal/modules/structured"
	"github.com/florune/anvil-mcp/internal/modules/winops"
	"github.com/florune/anvil-mcp/internal/registry"
	"github.com/florune/anvil-mcp/internal/security"
	"github.com/florune/anvil-mcp/internal/syntax"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// version can be overridden at build time via -ldflags "-X main.version=...".
// Without it, the module version recorded by `go install ...@vX` is used.
var version = ""

func init() {
	if version != "" {
		return
	}
	version = "0.2.0-dev"
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		version = bi.Main.Version
	}
}

type anvilInfoInput struct{}

type anvilInfoOutput struct {
	Name              string          `json:"name"`
	Version           string          `json:"version"`
	ConfigPath        string          `json:"config_path"`
	AllowedRoots      []string        `json:"allowed_roots"`
	WorkspaceRoot     string          `json:"workspace_root" jsonschema:"Directory that relative paths resolve against"`
	WorkspaceSource   string          `json:"workspace_root_source" jsonschema:"config, client_roots, cwd or first_root"`
	EnabledModules    []string        `json:"enabled_modules"`
	RegisteredModules []string        `json:"registered_modules"`
	Profile           string          `json:"profile"`
	SyntaxEngine      string          `json:"syntax_engine" jsonschema:"tree-sitter (precise outlines for C/C++/C#/Java/JS/TS/Python/Rust/PHP/Vue) or heuristic"`
	ExposedTools      []string        `json:"exposed_tools"`
	Limits            anvilInfoLimits `json:"limits"`
}

type anvilInfoLimits struct {
	MaxOutputBytes int   `json:"max_output_bytes"`
	MaxFileBytes   int64 `json:"max_file_bytes"`
}

func main() {
	// Ensure all standard library logs go exclusively to stderr so stdout
	// remains strictly reserved for MCP JSON-RPC stdio frames.
	log.SetOutput(os.Stderr)
	logger := log.New(os.Stderr, "[anvil-mcp] ", log.LstdFlags)
	flag.CommandLine.SetOutput(os.Stderr)

	var (
		configPath    string
		rootsFlag     string
		workspaceFlag string
		showVersion   bool
	)
	flag.StringVar(&configPath, "config", "", "Path to YAML configuration file")
	flag.StringVar(&rootsFlag, "roots", "", "Comma-separated override for security.allowed_roots")
	flag.StringVar(&workspaceFlag, "workspace", "", "Directory relative tool paths resolve against (overrides security.workspace_root)")
	flag.BoolVar(&showVersion, "version", false, "Print version information and exit")
	flag.Parse()

	if showVersion {
		fmt.Fprintf(os.Stdout, "anvil-mcp %s\n", version)
		return
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		logger.Fatalf("failed to load config: %v", err)
	}
	if workspaceFlag != "" {
		if abs, err := filepath.Abs(workspaceFlag); err == nil {
			cfg.Security.WorkspaceRoot = abs
		}
	}
	if rootsFlag != "" {
		if err := cfg.ApplyRootsOverride(rootsFlag); err != nil {
			logger.Fatalf("invalid -roots override: %v", err)
		}
	}

	guard, err := security.NewGuard(cfg.Security.AllowedRoots)
	if err != nil {
		logger.Fatalf("failed to initialize path guard: %v", err)
	}
	cwd, _ := os.Getwd()
	chooseInitialBase(cfg, guard, cwd)
	logger.Printf("relative paths resolve against %s (%s)", guard.Base(), guard.BaseSource())

	modules := buildModules(cfg, guard)
	server, err := newServer(cfg, guard, modules)
	if err != nil {
		closeModules(logger, modules)
		logger.Fatalf("failed to initialize MCP server: %v", err)
	}
	defer closeModules(logger, modules)

	if cfg.ConfigPath != "" {
		logger.Printf("loaded config from %s", cfg.ConfigPath)
	} else {
		logger.Printf("using built-in defaults (no config file found)")
	}
	logger.Printf("starting %s v%s with %d allowed root(s)", cfg.Server.Name, cfg.Server.Version, len(guard.AllowedRoots()))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := server.Run(ctx, &mcp.StdioTransport{}); err != nil && !errors.Is(err, context.Canceled) {
		logger.Fatalf("server exited with error: %v", err)
	}
	logger.Printf("shutdown complete")
}

func buildModules(cfg *config.Config, guard *security.Guard) []registry.Module {
	var modules []registry.Module
	if cfg.Files.Enabled {
		modules = append(modules, files.New(cfg.Files, cfg.Security, guard))
	}
	if cfg.Exec.Enabled {
		modules = append(modules, execops.New(cfg.Exec, cfg.Security, guard))
	}
	if cfg.Code.Enabled {
		modules = append(modules, code.New(cfg.Code, cfg.Security, guard))
	}
	if cfg.Structured.Enabled {
		modules = append(modules, structured.New(cfg.Structured, cfg.Security, guard))
	}
	if cfg.Search.Enabled {
		modules = append(modules, search.New(cfg.Search, cfg.Security, guard))
	}
	if cfg.Git.Enabled {
		modules = append(modules, gitops.New(cfg.Git, cfg.Security, guard))
	}
	if cfg.Net.Enabled {
		modules = append(modules, netops.New(cfg.Net, cfg.Security, guard))
	}
	if cfg.WinOps.Enabled {
		modules = append(modules, winops.New(cfg.WinOps, cfg.Security, guard))
	}
	return modules
}

func newServer(cfg *config.Config, guard *security.Guard, modules []registry.Module) (*mcp.Server, error) {
	// The build-stamped version wins unless the config pins one explicitly.
	if cfg.Server.Version == "" {
		cfg.Server.Version = version
	}
	srvVersion := cfg.Server.Version

	roots := &rootsSyncer{cfg: cfg, guard: guard, logger: log.New(os.Stderr, "[anvil-mcp] ", log.LstdFlags)}
	server := mcp.NewServer(&mcp.Implementation{
		Name:    cfg.Server.Name,
		Version: srvVersion,
	}, &mcp.ServerOptions{
		InitializedHandler:      roots.onInitialized,
		RootsListChangedHandler: roots.onRootsChanged,
	})

	registeredNames := make([]string, 0, len(modules))
	for _, mod := range modules {
		if err := mod.Register(server); err != nil {
			return nil, fmt.Errorf("register module %q: %w", mod.Name(), err)
		}
		registeredNames = append(registeredNames, mod.Name())
	}

	exposed := new([]string)
	registerInfoTool(server, cfg, guard, registeredNames, exposed)
	names, err := applyProfile(server, cfg.Server.Profile, cfg.Server.DisabledTools)
	if err != nil {
		return nil, err
	}
	*exposed = names
	return server, nil
}

func registerInfoTool(server *mcp.Server, cfg *config.Config, guard *security.Guard, registeredNames []string, exposed *[]string) {
	enabled := configuredEnabledModules(cfg)
	configSource := cfg.ConfigPath
	if configSource == "" {
		configSource = "built-in defaults"
	}

	mcp.AddTool(server, &mcp.Tool{
		Name: "anvil_info",
		Description: "Return anvil-mcp server version, active allowed root directories, " +
			"enabled modules, and payload limits. Use this to verify workspace access and configuration.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Anvil MCP Server Info",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, func(_ context.Context, _ *mcp.CallToolRequest, _ anvilInfoInput) (*mcp.CallToolResult, any, error) {
		info := anvilInfoOutput{
			Name:              cfg.Server.Name,
			Version:           cfg.Server.Version,
			ConfigPath:        configSource,
			AllowedRoots:      guard.AllowedRoots(),
			WorkspaceRoot:     guard.Base(),
			WorkspaceSource:   guard.BaseSource(),
			EnabledModules:    enabled,
			RegisteredModules: registeredNames,
			Profile:           cfg.Server.Profile,
			SyntaxEngine:      syntax.Engine(),
			ExposedTools:      *exposed,
			Limits: anvilInfoLimits{
				MaxOutputBytes: cfg.Security.MaxOutputBytes,
				MaxFileBytes:   cfg.Security.MaxFileBytes,
			},
		}
		return mcpkit.JSON(info, cfg.Security.MaxOutputBytes), nil, nil
	})
}

func configuredEnabledModules(cfg *config.Config) []string {
	var out []string
	if cfg.Files.Enabled {
		out = append(out, "files")
	}
	if cfg.Exec.Enabled {
		out = append(out, "exec")
	}
	if cfg.Code.Enabled {
		out = append(out, "code")
	}
	if cfg.Structured.Enabled {
		out = append(out, "structured")
	}
	if cfg.Search.Enabled {
		out = append(out, "search")
	}
	if cfg.Git.Enabled {
		out = append(out, "git")
	}
	if cfg.Net.Enabled {
		out = append(out, "net")
	}
	if cfg.WinOps.Enabled {
		out = append(out, "winops")
	}
	return out
}

func closeModules(logger *log.Logger, modules []registry.Module) {
	for i := len(modules) - 1; i >= 0; i-- {
		if err := modules[i].Close(); err != nil {
			logger.Printf("error closing module %q: %v", modules[i].Name(), err)
		}
	}
}
