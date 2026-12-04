package main

import (
	"context"
	"slices"
	"testing"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func toolNamesFor(t *testing.T, profile string, disabled []string) ([]string, error) {
	t.Helper()
	cfg := config.Default()
	cfg.Security.AllowedRoots = []string{t.TempDir()}
	cfg.Server.Profile = profile
	cfg.Server.DisabledTools = disabled
	guard, err := security.NewGuard(cfg.Security.AllowedRoots)
	if err != nil {
		t.Fatal(err)
	}
	server, err := newServer(cfg, guard, buildModules(cfg, guard))
	if err != nil {
		return nil, err
	}
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names, nil
}

func TestProfiles(t *testing.T) {
	full, err := toolNamesFor(t, "full", nil)
	if err != nil {
		t.Fatal(err)
	}
	minimal, err := toolNamesFor(t, "minimal", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(minimal) >= len(full) {
		t.Fatalf("minimal (%d) should expose fewer tools than full (%d)", len(minimal), len(full))
	}
	for _, want := range []string{"anvil_info", "fast_search", "code_outline"} {
		if !slices.Contains(minimal, want) {
			t.Errorf("minimal missing %s: %v", want, minimal)
		}
	}
	if slices.Contains(minimal, "struct_patch") || slices.Contains(minimal, "clipboard_tool") {
		t.Errorf("minimal exposes tools outside the profile: %v", minimal)
	}

	// Every tool that exists must belong to the dev profile or be intentionally excluded.
	devOnlyExcluded := map[string]bool{"clipboard_tool": true}
	dev, _ := toolNamesFor(t, "dev", nil)
	for _, n := range full {
		if !slices.Contains(dev, n) && !devOnlyExcluded[n] {
			t.Errorf("tool %q is not in the dev profile; add it to profileTools or devOnlyExcluded", n)
		}
	}

	disabled, err := toolNamesFor(t, "full", []string{"fast_search", "anvil_info"})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(disabled, "fast_search") || !slices.Contains(disabled, "anvil_info") {
		t.Errorf("disabled_tools not applied correctly (anvil_info must stay): %v", disabled)
	}

	if _, err := toolNamesFor(t, "bogus", nil); err == nil {
		t.Error("expected error for unknown profile")
	}
}
