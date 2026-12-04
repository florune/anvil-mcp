package search

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newTestModule(t *testing.T, root string) *Module {
	t.Helper()
	guard, err := security.NewGuard([]string{root})
	if err != nil {
		t.Fatalf("NewGuard failed: %v", err)
	}
	cfg := config.Default()
	return New(cfg.Search, cfg.Security, guard)
}

func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil {
		t.Fatal("nil CallToolResult")
	}
	if len(res.Content) != 1 {
		t.Fatalf("len(Content) = %d, want 1", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("Content[0] = %T, want *mcp.TextContent", res.Content[0])
	}
	return tc.Text
}

func decodeResult[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", resultText(t, res))
	}
	var out T
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatalf("unmarshal result JSON failed: %v\nraw:\n%s", err, resultText(t, res))
	}
	return out
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func boolPtr(v bool) *bool { return &v }
func intPtr(v int) *int    { return &v }

func TestModuleRegisterMCPTools(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root)
	if mod.Name() != "search" {
		t.Fatalf("Name() = %q, want search", mod.Name())
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0.0.1"}, nil)
	if err := mod.Register(srv); err != nil {
		t.Fatalf("Register failed: %v", err)
	}

	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()

	cli := mcp.NewClient(&mcp.Implementation{Name: "cli", Version: "0.0.1"}, nil)
	cs, err := cli.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	list, err := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	got := map[string]bool{}
	for _, tool := range list.Tools {
		got[tool.Name] = true
	}
	for _, want := range []string{"fast_search", "batch_replace"} {
		if !got[want] {
			t.Errorf("expected tool %q to be registered", want)
		}
	}
	if err := mod.Close(); err != nil {
		t.Errorf("Close failed: %v", err)
	}
}

func TestFastSearchFeatures(t *testing.T) {
	root := t.TempDir()

	longUnicode := "needle " + strings.Repeat("中文日志内容🔥", 40)
	writeFile(t, filepath.Join(root, "a.go"), []byte("line1\nline2\nNeedle here\nline4\nline5\n"))
	writeFile(t, filepath.Join(root, "b.ts"), []byte("const x = 1\nconst y = 'NEEDLE_123'\n"+longUnicode+"\n"))
	writeFile(t, filepath.Join(root, "c.vue"), []byte("<script>\nconst needle = true\n</script>\n"))
	writeFile(t, filepath.Join(root, "node_modules", "ignored.ts"), []byte("needle inside node_modules\n"))
	writeFile(t, filepath.Join(root, ".git", "config"), []byte("needle inside git\n"))
	writeFile(t, filepath.Join(root, "bin.dat"), []byte("needle\x00\x01\x02"))

	mod := newTestModule(t, root)

	// 1. Default case-insensitive literal search with default context_lines (2).
	res, _, _ := mod.handleFastSearch(context.Background(), nil, fastSearchInput{
		Path:  root,
		Query: "needle",
	})
	out := decodeResult[fastSearchOutput](t, res)
	if out.FilesScanned != 3 || out.MatchedFiles != 3 || out.TotalHits != 4 || out.Truncated {
		t.Fatalf("unexpected default search stats: %+v", out)
	}
	// First hit is a.go:3 with 2 context lines before and after.
	if out.Hits[0].File != "a.go" || out.Hits[0].Line != 3 || len(out.Hits[0].Before) != 2 || len(out.Hits[0].After) != 2 {
		t.Errorf("unexpected hit[0] context: %+v", out.Hits[0])
	}
	// Long UTF-8 line in b.ts:3 must be safely truncated to valid UTF-8 <= 240 bytes.
	longHit := out.Hits[2]
	if longHit.File != "b.ts" || longHit.Line != 3 {
		t.Fatalf("expected longHit at b.ts:3, got %+v", longHit)
	}
	if !utf8.ValidString(longHit.Text) || len(longHit.Text) > maxSearchLineBytes || !strings.HasSuffix(longHit.Text, "...") {
		t.Errorf("long UTF-8 line truncation invalid: len=%d valid=%v text=%q", len(longHit.Text), utf8.ValidString(longHit.Text), longHit.Text)
	}

	// 2. Explicit context_lines: 0 returns no Before/After.
	resNoCtx, _, _ := mod.handleFastSearch(context.Background(), nil, fastSearchInput{
		Path:          root,
		Query:         "Needle",
		CaseSensitive: true,
		ContextLines:  intPtr(0),
	})
	outNoCtx := decodeResult[fastSearchOutput](t, resNoCtx)
	if len(outNoCtx.Hits) != 1 || outNoCtx.Hits[0].File != "a.go" || len(outNoCtx.Hits[0].Before) != 0 || len(outNoCtx.Hits[0].After) != 0 {
		t.Errorf("case_sensitive + context_lines=0 unexpected: %+v", outNoCtx)
	}

	// 3. Comma-separated glob + regex + max_hits truncation.
	resGlob, _, _ := mod.handleFastSearch(context.Background(), nil, fastSearchInput{
		Path:    root,
		Query:   `needle(_\d+)?`,
		Regex:   true,
		Glob:    "*.ts, *.vue",
		MaxHits: 2,
	})
	outGlob := decodeResult[fastSearchOutput](t, resGlob)
	if outGlob.FilesScanned != 2 || outGlob.TotalHits != 3 || len(outGlob.Hits) != 2 || !outGlob.Truncated {
		t.Errorf("glob+regex+max_hits unexpected: %+v", outGlob)
	}
}

func TestBatchReplaceSafetyAndFeatures(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root)

	// 1. Default dry_run=true and case_sensitive=true; CRLF file vs LF file.
	crlfFile := filepath.Join(root, "win.go")
	origCRLF := "package main\r\nvar Foo = 1\r\nvar foo = 2\r\n"
	writeFile(t, crlfFile, []byte(origCRLF))

	lfFile := filepath.Join(root, "unix.go")
	origLF := "package main\nfunc call() { _ = Foo }\n"
	writeFile(t, lfFile, []byte(origLF))

	// Dry-run preview (omitted dry_run & case_sensitive).
	resDry, _, _ := mod.handleBatchReplace(context.Background(), nil, batchReplaceInput{
		Path:    root,
		Find:    "Foo",
		Replace: "Bar",
		Glob:    "*.go",
	})
	outDry := decodeResult[batchReplaceOutput](t, resDry)
	if !outDry.DryRun || !outDry.CaseSensitive || outDry.Applied || outDry.FilesMatched != 2 || outDry.TotalReplacements != 2 {
		t.Fatalf("unexpected dry_run result: %+v", outDry)
	}
	// Disk MUST remain untouched.
	if b, _ := os.ReadFile(crlfFile); string(b) != origCRLF {
		t.Fatalf("dry_run modified crlfFile on disk!")
	}

	// Apply live (dry_run: false).
	resApply, _, _ := mod.handleBatchReplace(context.Background(), nil, batchReplaceInput{
		Path:    root,
		Find:    "Foo",
		Replace: "Bar",
		Glob:    "*.go",
		DryRun:  boolPtr(false),
	})
	outApply := decodeResult[batchReplaceOutput](t, resApply)
	if outApply.DryRun || !outApply.Applied || outApply.TotalReplacements != 2 {
		t.Fatalf("unexpected apply result: %+v", outApply)
	}

	// Verify CRLF preserved and lowercase 'foo' untouched (case_sensitive default true).
	afterCRLF, _ := os.ReadFile(crlfFile)
	wantCRLF := "package main\r\nvar Bar = 1\r\nvar foo = 2\r\n"
	if string(afterCRLF) != wantCRLF {
		t.Errorf("CRLF file after apply = %q, want %q", string(afterCRLF), wantCRLF)
	}
	// Verify LF preserved.
	afterLF, _ := os.ReadFile(lfFile)
	wantLF := "package main\nfunc call() { _ = Bar }\n"
	if string(afterLF) != wantLF {
		t.Errorf("LF file after apply = %q, want %q", string(afterLF), wantLF)
	}

	// 2. Regex capture group replacement ($1).
	reFile := filepath.Join(root, "ids.txt")
	writeFile(t, reFile, []byte("item_10 and item_20\n"))
	resRegex, _, _ := mod.handleBatchReplace(context.Background(), nil, batchReplaceInput{
		Path:    reFile,
		Find:    `item_(\d+)`,
		Replace: `node_$1`,
		Regex:   true,
		DryRun:  boolPtr(false),
	})
	outRegex := decodeResult[batchReplaceOutput](t, resRegex)
	if !outRegex.Applied || outRegex.TotalReplacements != 2 {
		t.Fatalf("regex replace unexpected: %+v", outRegex)
	}
	if b, _ := os.ReadFile(reFile); string(b) != "node_10 and node_20\n" {
		t.Errorf("regex replace content = %q", string(b))
	}

	// 3. Literal case-insensitive replacement must NOT expand '$1'.
	litFile := filepath.Join(root, "literal.txt")
	writeFile(t, litFile, []byte("PRICE and price\n"))
	resLit, _, _ := mod.handleBatchReplace(context.Background(), nil, batchReplaceInput{
		Path:          litFile,
		Find:          "price",
		Replace:       "$100",
		CaseSensitive: boolPtr(false),
		DryRun:        boolPtr(false),
	})
	if resLit.IsError {
		t.Fatalf("literal ci replace failed: %s", resultText(t, resLit))
	}
	if b, _ := os.ReadFile(litFile); string(b) != "$100 and $100\n" {
		t.Errorf("literal ci replace mangled '$': got %q", string(b))
	}
}

func TestBatchReplaceMaxFilesRefusalAndSymlinkSkip(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root)

	// Create 4 matching files, set max_files=2.
	for i := 1; i <= 4; i++ {
		writeFile(t, filepath.Join(root, fmt.Sprintf("f%d.txt", i)), []byte("OLD_TOKEN\n"))
	}

	// Live write MUST refuse and modify ZERO files.
	resRefuse, _, _ := mod.handleBatchReplace(context.Background(), nil, batchReplaceInput{
		Path:     root,
		Find:     "OLD_TOKEN",
		Replace:  "NEW_TOKEN",
		MaxFiles: 2,
		DryRun:   boolPtr(false),
	})
	if !resRefuse.IsError {
		t.Fatalf("expected live batch_replace exceeding max_files to fail, got: %s", resultText(t, resRefuse))
	}
	for i := 1; i <= 4; i++ {
		b, _ := os.ReadFile(filepath.Join(root, fmt.Sprintf("f%d.txt", i)))
		if string(b) != "OLD_TOKEN\n" {
			t.Fatalf("f%d.txt was modified despite max_files refusal!", i)
		}
	}

	// Dry-run exceeding max_files returns truncated preview safely.
	resDryTrunc, _, _ := mod.handleBatchReplace(context.Background(), nil, batchReplaceInput{
		Path:     root,
		Find:     "OLD_TOKEN",
		Replace:  "NEW_TOKEN",
		MaxFiles: 2,
		DryRun:   boolPtr(true),
	})
	outDryTrunc := decodeResult[batchReplaceOutput](t, resDryTrunc)
	if !outDryTrunc.Truncated || outDryTrunc.FilesMatched != 4 || len(outDryTrunc.Changes) != 2 {
		t.Errorf("expected dry_run truncated preview (2 of 4), got %+v", outDryTrunc)
	}

	// Symlink skip protection.
	symDir := filepath.Join(root, "symtest")
	targetFile := filepath.Join(root, "target.txt")
	writeFile(t, targetFile, []byte("SYM_TOKEN\n"))
	if err := os.MkdirAll(symDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(symDir, "link.txt")
	if err := os.Symlink(targetFile, linkPath); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}

	// Directory batch_replace must skip symlink.
	resSymDir, _, _ := mod.handleBatchReplace(context.Background(), nil, batchReplaceInput{
		Path:    symDir,
		Find:    "SYM_TOKEN",
		Replace: "CHANGED",
		DryRun:  boolPtr(false),
	})
	outSymDir := decodeResult[batchReplaceOutput](t, resSymDir)
	if outSymDir.FilesMatched != 0 || outSymDir.Applied {
		t.Errorf("batch_replace should skip symlinks in dir, got %+v", outSymDir)
	}
	if b, _ := os.ReadFile(targetFile); string(b) != "SYM_TOKEN\n" {
		t.Error("symlink target was mutated during directory batch_replace!")
	}

	// Direct symlink path must be refused.
	if resSymDirect, _, _ := mod.handleBatchReplace(context.Background(), nil, batchReplaceInput{
		Path:    linkPath,
		Find:    "SYM_TOKEN",
		Replace: "CHANGED",
		DryRun:  boolPtr(false),
	}); !resSymDirect.IsError {
		t.Error("batch_replace must refuse direct symlink path")
	}
}

func TestSearchPathGuardEnforcement(t *testing.T) {
	base := t.TempDir()
	allowed := filepath.Join(base, "allowed")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(outside, "secret.txt"), []byte("secret\n"))

	mod := newTestModule(t, allowed)
	if res, _, _ := mod.handleFastSearch(context.Background(), nil, fastSearchInput{Path: outside, Query: "secret"}); !res.IsError {
		t.Error("fast_search must reject outside path")
	}
	if res, _, _ := mod.handleBatchReplace(context.Background(), nil, batchReplaceInput{Path: outside, Find: "secret", Replace: "x"}); !res.IsError {
		t.Error("batch_replace must reject outside path")
	}
}
