package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestFileURIToPath(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows paths")
	}
	cases := map[string]string{
		"file:///D:/workspace/proj":   `D:\workspace\proj`,
		"file:///d%3A/workspace/proj": `d:\workspace\proj`,
		"file:///C:/My%20Docs/x":      `C:\My Docs\x`,
		"file://server/share/x":       `\\server\share\x`,
	}
	for in, want := range cases {
		got, ok := fileURIToPath(in)
		if !ok || got != want {
			t.Errorf("fileURIToPath(%q) = %q,%v want %q", in, got, ok, want)
		}
	}
	if _, ok := fileURIToPath("https://example.com"); ok {
		t.Error("non-file URI must be rejected")
	}
}

func TestClientRootsBecomeBase(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Security.AllowedRoots = []string{root}
	guard, err := security.NewGuard(cfg.Security.AllowedRoots)
	if err != nil {
		t.Fatal(err)
	}
	chooseInitialBase(cfg, guard, os.TempDir()) // cwd outside roots -> first_root
	if guard.BaseSource() != "first_root" {
		t.Fatalf("initial source = %s", guard.BaseSource())
	}
	server, err := newServer(cfg, guard, buildModules(cfg, guard))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "ide", Version: "1"}, nil)
	client.AddRoots(&mcp.Root{URI: "file:///" + filepath.ToSlash(proj), Name: "proj"}) //nolint:staticcheck
	// Roots need the stateful handshake of protocol versions before 2026-07-28.
	cs, err := client.Connect(ctx, ct, &mcp.ClientSessionOptions{ProtocolVersion: "2025-06-18"})
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	deadline := time.Now().Add(3 * time.Second)
	for guard.BaseSource() != "client_roots" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "anvil_info", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	var info anvilInfoOutput
	_ = json.Unmarshal([]byte(res.Content[0].(*mcp.TextContent).Text), &info)
	if info.WorkspaceSource != "client_roots" || !strings.HasSuffix(strings.ToLower(info.WorkspaceRoot), "proj") {
		t.Fatalf("expected client root as base, got %q (%s)", info.WorkspaceRoot, info.WorkspaceSource)
	}

	// A pinned workspace_root is not overridden by client roots.
	cfg.Security.WorkspaceRoot = root
	r := &rootsSyncer{cfg: cfg, guard: guard}
	guard.TrySetBase(root, "config")
	r.sync(ss)
	time.Sleep(200 * time.Millisecond)
	if guard.BaseSource() != "config" {
		t.Fatalf("pinned workspace_root was overridden: %s", guard.BaseSource())
	}
}
