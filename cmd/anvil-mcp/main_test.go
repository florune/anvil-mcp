package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/registry"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type stubModule struct {
	name       string
	registered bool
	closed     bool
}

func (m *stubModule) Name() string { return m.name }
func (m *stubModule) Register(_ *mcp.Server) error {
	m.registered = true
	return nil
}
func (m *stubModule) Close() error {
	m.closed = true
	return nil
}

func TestAnvilInfoToolEndToEnd(t *testing.T) {
	root := t.TempDir()
	cfg := config.Default()
	cfg.Security.AllowedRoots = []string{root}
	cfg.WinOps.Enabled = false

	guard, err := security.NewGuard(cfg.Security.AllowedRoots)
	if err != nil {
		t.Fatalf("NewGuard failed: %v", err)
	}

	mod := &stubModule{name: "stub"}
	modules := []registry.Module{mod}

	server, err := newServer(cfg, guard, modules)
	if err != nil {
		t.Fatalf("newServer failed: %v", err)
	}
	if !mod.registered {
		t.Fatal("expected stub module Register to be called")
	}

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server.Connect failed: %v", err)
	}
	defer serverSession.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.0.1"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client.Connect failed: %v", err)
	}
	defer clientSession.Close()

	// Verify tool discovery.
	listRes, err := clientSession.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	found := false
	for _, tool := range listRes.Tools {
		if tool.Name == "anvil_info" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("anvil_info not found in tool list: %+v", listRes.Tools)
	}

	// Verify tool invocation.
	callRes, err := clientSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "anvil_info",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("CallTool(anvil_info) failed: %v", err)
	}
	if callRes.IsError {
		t.Fatalf("CallTool(anvil_info) returned IsError=true")
	}
	if len(callRes.Content) != 1 {
		t.Fatalf("len(Content) = %d, want 1", len(callRes.Content))
	}
	tc, ok := callRes.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("Content[0] type = %T, want *mcp.TextContent", callRes.Content[0])
	}

	var out anvilInfoOutput
	if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
		t.Fatalf("unmarshal anvil_info output failed: %v\nraw: %s", err, tc.Text)
	}
	if out.Name != "anvil-mcp" || out.Version != version || version == "" {
		t.Errorf("unexpected server identity: %+v", out)
	}
	if len(out.AllowedRoots) != 1 {
		t.Errorf("AllowedRoots = %v, want 1 root", out.AllowedRoots)
	}
	if len(out.RegisteredModules) != 1 || out.RegisteredModules[0] != "stub" {
		t.Errorf("RegisteredModules = %v, want [stub]", out.RegisteredModules)
	}
	for _, m := range out.EnabledModules {
		if m == "winops" {
			t.Errorf("winops was disabled in config but appeared in EnabledModules: %v", out.EnabledModules)
		}
	}

	// Verify closeModules closes registered modules.
	var logBuf bytes.Buffer
	closeModules(log.New(&logBuf, "", 0), modules)
	if !mod.closed {
		t.Error("expected stub module Close to be called")
	}
}

func TestStdioTransportEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping binary build stdio test in -short mode")
	}

	binName := "anvil-mcp"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)

	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}

	// Verify -version flag.
	verOut, err := exec.Command(binPath, "-version").CombinedOutput()
	if err != nil {
		t.Fatalf("-version failed: %v\n%s", err, string(verOut))
	}
	if !strings.Contains(string(verOut), "anvil-mcp") {
		t.Errorf("unexpected -version output: %q", string(verOut))
	}

	// Verify live MCP stdio transport with -roots override and zero stdout pollution.
	rootDir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var stderrBuf bytes.Buffer
	cmd := exec.Command(binPath, "-roots", rootDir)
	cmd.Dir = rootDir // zero-config directory (no config.yaml present)
	cmd.Stderr = &stderrBuf

	client := mcp.NewClient(&mcp.Implementation{Name: "stdio-test-client", Version: "0.0.1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("client.Connect over stdio failed: %v\nstderr:\n%s", err, stderrBuf.String())
	}

	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "anvil_info",
		Arguments: map[string]any{},
	})
	if err != nil {
		_ = session.Close()
		t.Fatalf("CallTool(anvil_info) over stdio failed: %v\nstderr:\n%s", err, stderrBuf.String())
	}
	if err := session.Close(); err != nil {
		t.Fatalf("session.Close failed: %v", err)
	}

	if res.IsError || len(res.Content) != 1 {
		t.Fatalf("unexpected CallToolResult: %+v", res)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("Content[0] = %T, want *mcp.TextContent", res.Content[0])
	}
	var out anvilInfoOutput
	if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
		t.Fatalf("invalid JSON from anvil_info: %v\nraw: %s", err, tc.Text)
	}
	if out.ConfigPath != "built-in defaults" {
		t.Errorf("ConfigPath = %q, want built-in defaults", out.ConfigPath)
	}
	if len(out.AllowedRoots) != 1 {
		t.Errorf("AllowedRoots = %v, want 1 root", out.AllowedRoots)
	}
	foundCode := false
	for _, m := range out.RegisteredModules {
		if m == "code" {
			foundCode = true
			break
		}
	}
	if !foundCode {
		t.Errorf("expected 'code' in RegisteredModules, got %v", out.RegisteredModules)
	}
	if !strings.Contains(stderrBuf.String(), "[anvil-mcp]") {
		t.Errorf("expected startup logs on stderr, got %q", stderrBuf.String())
	}
}

func TestAllToolsDeclareAllFourAnnotationHints(t *testing.T) {
	root := t.TempDir()
	cfg := config.Default()
	cfg.Security.AllowedRoots = []string{root}
	cfg.Exec.Enabled = true
	cfg.Server.Profile = "full"

	guard, err := security.NewGuard(cfg.Security.AllowedRoots)
	if err != nil {
		t.Fatalf("NewGuard failed: %v", err)
	}

	modules := buildModules(cfg, guard)
	defer func() {
		var buf bytes.Buffer
		closeModules(log.New(&buf, "", 0), modules)
	}()

	server, err := newServer(cfg, guard, modules)
	if err != nil {
		t.Fatalf("newServer failed: %v", err)
	}

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server.Connect failed: %v", err)
	}
	defer serverSession.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "annotations-test-client", Version: "0.0.1"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client.Connect failed: %v", err)
	}
	defer clientSession.Close()

	listRes, err := clientSession.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	if len(listRes.Tools) != 34 {
		t.Fatalf("expected 34 tools, got %d", len(listRes.Tools))
	}

	requiredHints := []string{"readOnlyHint", "destructiveHint", "idempotentHint", "openWorldHint"}
	for _, tool := range listRes.Tools {
		if tool.Annotations == nil {
			t.Errorf("tool %q has nil Annotations", tool.Name)
			continue
		}
		if tool.Annotations.Title == "" {
			t.Errorf("tool %q has empty Annotations.Title", tool.Name)
		}
		if tool.Annotations.DestructiveHint == nil {
			t.Errorf("tool %q has nil DestructiveHint", tool.Name)
		}
		if tool.Annotations.OpenWorldHint == nil {
			t.Errorf("tool %q has nil OpenWorldHint", tool.Name)
		}

		raw, err := json.Marshal(tool.Annotations)
		if err != nil {
			t.Errorf("tool %q marshal Annotations failed: %v", tool.Name, err)
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Errorf("tool %q unmarshal Annotations JSON failed: %v", tool.Name, err)
			continue
		}
		for _, key := range requiredHints {
			val, ok := m[key]
			if !ok {
				t.Errorf("tool %q missing JSON hint %q in %s", tool.Name, key, string(raw))
				continue
			}
			if _, isBool := val.(bool); !isBool {
				t.Errorf("tool %q hint %q = %T (%v), want bool", tool.Name, key, val, val)
			}
		}
	}
}
