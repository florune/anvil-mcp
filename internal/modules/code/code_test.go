package code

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

func newTestModule(t *testing.T, root string, maxOut int) *Module {
	t.Helper()
	guard, err := security.NewGuard([]string{root})
	if err != nil {
		t.Fatalf("NewGuard failed: %v", err)
	}
	cfg := config.Default()
	if maxOut > 0 {
		cfg.Security.MaxOutputBytes = maxOut
	}
	return New(cfg.Code, cfg.Security, guard)
}

func decodeResult[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	if res == nil {
		t.Fatal("nil CallToolResult")
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", resultText(t, res))
	}
	var out T
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatalf("unmarshal result JSON failed: %v\nraw:\n%s", err, resultText(t, res))
	}
	return out
}

func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("len(Content) = %d, want 1", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("Content[0] = %T, want *mcp.TextContent", res.Content[0])
	}
	return tc.Text
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestModuleRegisterMCPTools(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root, 0)
	if mod.Name() != "code" {
		t.Fatalf("Name() = %q, want code", mod.Name())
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
	got := make(map[string]bool)
	for _, tool := range list.Tools {
		got[tool.Name] = true
	}
	for _, want := range []string{"project_map", "code_outline", "code_find_symbol"} {
		if !got[want] {
			t.Errorf("expected tool %q to be registered", want)
		}
	}
	if err := mod.Close(); err != nil {
		t.Errorf("Close failed: %v", err)
	}
}

func TestProjectMap(t *testing.T) {
	root := t.TempDir()

	// Real project files.
	writeTestFile(t, filepath.Join(root, "go.mod"), `module example.com/demo

go 1.26.0

require (
	github.com/direct/one v1.0.0
	github.com/direct/two v1.2.0
	github.com/indirect/dep v0.5.0 // indirect
)
`)
	writeTestFile(t, filepath.Join(root, "package.json"), `{
  "name": "demo-web",
  "version": "1.0.0",
  "scripts": { "build": "vite build", "dev": "vite" },
  "dependencies": { "vue": "^3.5.0" },
  "devDependencies": { "vite": "^6.0.0", "typescript": "^5.7.0" }
}`)
	writeTestFile(t, filepath.Join(root, "Cargo.toml"), `[package]
name = "demo-rs"
edition = "2021"
`)
	writeTestFile(t, filepath.Join(root, "pyproject.toml"), `[project]
name = "demo-py"
`)
	writeTestFile(t, filepath.Join(root, "cmd", "demo", "main.go"), "package main\nfunc main() {}\n")
	writeTestFile(t, filepath.Join(root, "internal", "svc.go"), "package internal\n")
	writeTestFile(t, filepath.Join(root, "src", "index.ts"), "export const x = 1\n")
	writeTestFile(t, filepath.Join(root, "Makefile"), "all:\n\tgo test ./...\n")
	writeTestFile(t, filepath.Join(root, "Dockerfile"), "FROM scratch\n")

	// Noisy directories that MUST be skipped.
	writeTestFile(t, filepath.Join(root, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeTestFile(t, filepath.Join(root, "node_modules", "pkg", "index.js"), "module.exports = {}\n")
	writeTestFile(t, filepath.Join(root, "vendor", "lib", "a.go"), "package lib\n")

	mod := newTestModule(t, root, 0)
	res, _, err := mod.handleProjectMap(context.Background(), nil, projectMapInput{
		Path:     root,
		MaxDepth: 3,
	})
	if err != nil {
		t.Fatalf("handleProjectMap error: %v", err)
	}

	out := decodeResult[projectMapOutput](t, res)

	// Ignored dirs must not appear in tree.
	for _, noisy := range []string{".git", "node_modules", "vendor"} {
		if strings.Contains(out.Tree, noisy) {
			t.Errorf("tree should skip %q, got:\n%s", noisy, out.Tree)
		}
	}

	// Verify manifests.
	if out.Manifests == nil || out.Manifests.GoMod == nil {
		t.Fatalf("missing go_mod manifest summary: %+v", out.Manifests)
	}
	if out.Manifests.GoMod.Module != "example.com/demo" || out.Manifests.GoMod.GoVersion != "1.26.0" || out.Manifests.GoMod.DirectDeps != 2 {
		t.Errorf("unexpected go.mod summary: %+v", out.Manifests.GoMod)
	}
	if out.Manifests.PackageJSON == nil || out.Manifests.PackageJSON.Name != "demo-web" ||
		out.Manifests.PackageJSON.DepsCount != 1 || out.Manifests.PackageJSON.DevDepCount != 2 ||
		len(out.Manifests.PackageJSON.Scripts) != 2 {
		t.Errorf("unexpected package.json summary: %+v", out.Manifests.PackageJSON)
	}
	if out.Manifests.CargoToml == nil || out.Manifests.CargoToml.Name != "demo-rs" || out.Manifests.CargoToml.Edition != "2021" {
		t.Errorf("unexpected Cargo.toml summary: %+v", out.Manifests.CargoToml)
	}
	if out.Manifests.PyProject == nil || out.Manifests.PyProject.Name != "demo-py" {
		t.Errorf("unexpected pyproject.toml summary: %+v", out.Manifests.PyProject)
	}

	// Verify entry points.
	entrySet := make(map[string]bool)
	for _, ep := range out.EntryPoints {
		entrySet[ep] = true
	}
	for _, want := range []string{"cmd/demo/main.go", "src/index.ts", "Makefile", "Dockerfile"} {
		if !entrySet[want] {
			t.Errorf("expected entry point %q in %v", want, out.EntryPoints)
		}
	}

	// Verify max_entries truncation.
	resTrunc, _, _ := mod.handleProjectMap(context.Background(), nil, projectMapInput{
		Path:       root,
		MaxEntries: 3,
	})
	outTrunc := decodeResult[projectMapOutput](t, resTrunc)
	if !outTrunc.TreeTruncated || outTrunc.TreeEntries != 3 {
		t.Errorf("expected TreeTruncated=true TreeEntries=3, got %+v", outTrunc)
	}
	if !strings.Contains(outTrunc.Tree, "truncated at 3 entries") {
		t.Errorf("expected truncation note in tree:\n%s", outTrunc.Tree)
	}
}

func TestCodeOutlineGoAST(t *testing.T) {
	root := t.TempDir()

	// Build a struct with 28 fields to test the 25-field cap.
	var bigFields strings.Builder
	for i := 1; i <= 28; i++ {
		fmt.Fprintf(&bigFields, "\tF%02d int\n", i)
	}

	goSrc := `package sample

import "context"

const (
	PublicConst  = 1
	privateConst = 2
)

var DefaultName = "demo"

type Runner interface {
	Run(ctx context.Context, name string) error
}

type Box[T any] struct {
	Value T
	label string
}

type BigStruct struct {
` + bigFields.String() + `}

type StringAlias = string

type internalHelper struct {
	id int
}

func (b *Box[T]) Get() T {
	return b.Value
}

func (b Box[T]) helper() string {
	return b.label
}

func MapSlice[T any, U any](in []T, fn func(T) U) []U {
	out := make([]U, len(in))
	for i, v := range in {
		out[i] = fn(v)
	}
	return out
}

func unexportedFunc() {}
`

	goFile := filepath.Join(root, "sample.go")
	writeTestFile(t, goFile, goSrc)

	mod := newTestModule(t, root, 0)

	// Full outline (exported_only = false).
	res, _, _ := mod.handleCodeOutline(context.Background(), nil, codeOutlineInput{Path: goFile})
	out := decodeResult[fileOutline](t, res)

	if out.Package != "sample" || out.Language != "go" {
		t.Fatalf("unexpected header: %+v", out)
	}

	byName := make(map[string]outlineDecl)
	var constDecl, varDecl *outlineDecl
	for i := range out.Declarations {
		d := out.Declarations[i]
		if d.Name != "" {
			byName[d.Name] = d
		}
		if d.Kind == "const" {
			constDecl = &out.Declarations[i]
		}
		if d.Kind == "var" {
			varDecl = &out.Declarations[i]
		}
	}

	// Verify exact line numbers for const and var.
	if constDecl == nil || constDecl.StartLine != 5 || constDecl.EndLine != 8 || len(constDecl.Names) != 2 {
		t.Errorf("unexpected const decl: %+v", constDecl)
	}
	if varDecl == nil || varDecl.StartLine != 10 || varDecl.EndLine != 10 {
		t.Errorf("unexpected var decl: %+v", varDecl)
	}

	// Verify interface.
	runner, ok := byName["Runner"]
	if !ok || runner.Kind != "interface" || runner.StartLine != 12 || runner.EndLine != 14 || len(runner.Methods) != 1 {
		t.Errorf("unexpected Runner decl: %+v", runner)
	}

	// Verify generic struct.
	box, ok := byName["Box"]
	if !ok || box.Kind != "struct" || box.TypeParams != "[T any]" || len(box.Fields) != 2 || box.StartLine != 16 || box.EndLine != 19 {
		t.Errorf("unexpected Box decl: %+v", box)
	}

	// Verify 25-field cap on BigStruct.
	big, ok := byName["BigStruct"]
	if !ok || len(big.Fields) != 26 || big.Fields[25] != "... (+3 more)" {
		t.Errorf("expected 25 fields + '... (+3 more)', got len=%d last=%q", len(big.Fields), func() string {
			if len(big.Fields) == 0 {
				return ""
			}
			return big.Fields[len(big.Fields)-1]
		}())
	}

	// Verify alias type.
	alias, ok := byName["StringAlias"]
	if !ok || alias.Kind != "type" || alias.Signature != "= string" {
		t.Errorf("unexpected StringAlias decl: %+v", alias)
	}

	// Verify pointer receiver method and value receiver method.
	getMethod, ok := byName["Get"]
	if !ok || getMethod.Kind != "method" || getMethod.Receiver != "(b *Box[T])" || getMethod.EndLine <= getMethod.StartLine {
		t.Errorf("unexpected Get method: %+v", getMethod)
	}
	helperMethod, ok := byName["helper"]
	if !ok || helperMethod.Kind != "method" || helperMethod.Receiver != "(b Box[T])" {
		t.Errorf("unexpected helper method: %+v", helperMethod)
	}

	// Verify generic func.
	mapFn, ok := byName["MapSlice"]
	if !ok || mapFn.Kind != "func" || mapFn.TypeParams != "[T any, U any]" || !strings.Contains(mapFn.Signature, "[]U") {
		t.Errorf("unexpected MapSlice decl: %+v", mapFn)
	}

	// Exported-only outline.
	resExp, _, _ := mod.handleCodeOutline(context.Background(), nil, codeOutlineInput{
		Path:         goFile,
		ExportedOnly: true,
	})
	outExp := decodeResult[fileOutline](t, resExp)
	for _, d := range outExp.Declarations {
		if d.Name == "internalHelper" || d.Name == "helper" || d.Name == "unexportedFunc" {
			t.Errorf("unexported decl %q should be excluded when exported_only=true", d.Name)
		}
		if d.Kind == "const" {
			if len(d.Names) != 1 || d.Names[0] != "PublicConst" {
				t.Errorf("const names with exported_only=true = %v, want [PublicConst]", d.Names)
			}
		}
	}

	// Directory mode (non-recursive).
	writeTestFile(t, filepath.Join(root, "nested", "skip.go"), "package nested\nfunc Skip() {}\n")
	resDir, _, _ := mod.handleCodeOutline(context.Background(), nil, codeOutlineInput{Path: root})
	outDir := decodeResult[dirOutlineOutput](t, resDir)
	if outDir.TotalFiles != 1 || len(outDir.Files) != 1 || outDir.Files[0].File != "sample.go" {
		t.Errorf("expected non-recursive directory outline with only sample.go, got %+v", outDir)
	}
}

func TestCodeOutlineNonGo(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root, 0)

	// TypeScript
	tsFile := filepath.Join(root, "app.ts")
	writeTestFile(t, tsFile, `export interface User {
  id: string
}
export type UserID = string
export enum Role { Admin, Guest }
export class UserService {
  async fetchUser(id: string): Promise<User> {
    if (id === "") {
      throw new Error("empty")
    }
    return { id }
  }
}
export const formatName = (name: string) => name.trim()
function internalHelper() {}
`)
	resTS, _, _ := mod.handleCodeOutline(context.Background(), nil, codeOutlineInput{Path: tsFile})
	outTS := decodeResult[fileOutline](t, resTS)
	tsNames := map[string]string{}
	for _, d := range flattenDecls(outTS.Declarations) {
		tsNames[d.Name] = d.Kind
	}
	for name, wantKind := range map[string]string{
		"User":           "interface",
		"UserID":         "type",
		"Role":           "enum",
		"UserService":    "class",
		"fetchUser":      "method",
		"formatName":     "func",
		"internalHelper": "func",
	} {
		if tsNames[name] != wantKind {
			t.Errorf("TS %q kind = %q, want %q (all: %+v)", name, tsNames[name], wantKind, tsNames)
		}
	}
	if _, hasIf := tsNames["if"]; hasIf {
		t.Error("control flow keyword 'if' must not be outlined as a method")
	}

	// Vue (must scan inside <script> and preserve exact 1-based line numbers)
	vueFile := filepath.Join(root, "Comp.vue")
	writeTestFile(t, vueFile, `<template>
  <div>function fakeInTemplate() {}</div>
</template>

<script setup lang="ts">
export interface Props {
  title: string
}
function handleClick() {}
</script>

<style scoped>
.box { color: red; }
</style>
`)
	resVue, _, _ := mod.handleCodeOutline(context.Background(), nil, codeOutlineInput{Path: vueFile})
	outVue := decodeResult[fileOutline](t, resVue)
	if len(flattenDecls(outVue.Declarations)) != 2 {
		t.Fatalf("Vue declarations = %+v, want 2 (Props, handleClick)", flattenDecls(outVue.Declarations))
	}
	if flattenDecls(outVue.Declarations)[0].Name != "Props" || flattenDecls(outVue.Declarations)[0].StartLine != 6 {
		t.Errorf("Vue decl[0] = %+v, want Props at line 6", flattenDecls(outVue.Declarations)[0])
	}
	if flattenDecls(outVue.Declarations)[1].Name != "handleClick" || flattenDecls(outVue.Declarations)[1].StartLine != 9 {
		t.Errorf("Vue decl[1] = %+v, want handleClick at line 9", flattenDecls(outVue.Declarations)[1])
	}

	// Python
	pyFile := filepath.Join(root, "worker.py")
	writeTestFile(t, pyFile, `class Worker:
    def run(self):
        pass
    def _secret(self):
        pass

async def start_all():
    pass
`)
	resPy, _, _ := mod.handleCodeOutline(context.Background(), nil, codeOutlineInput{Path: pyFile, ExportedOnly: true})
	outPy := decodeResult[fileOutline](t, resPy)
	if len(flattenDecls(outPy.Declarations)) != 3 {
		t.Fatalf("Python exported decls = %+v, want 3 (Worker, run, start_all)", flattenDecls(outPy.Declarations))
	}
	if flattenDecls(outPy.Declarations)[1].Kind != "method" || flattenDecls(outPy.Declarations)[2].Kind != "func" {
		t.Errorf("Python kinds unexpected: %+v", flattenDecls(outPy.Declarations))
	}

	// Rust
	rsFile := filepath.Join(root, "lib.rs")
	writeTestFile(t, rsFile, `pub struct Engine {
    id: u64,
}
pub trait Runnable {
    fn run(&self);
}
impl Engine {
    pub async fn start(&self) {}
    fn private_helper(&self) {}
}
`)
	resRs, _, _ := mod.handleCodeOutline(context.Background(), nil, codeOutlineInput{Path: rsFile, ExportedOnly: true})
	outRs := decodeResult[fileOutline](t, resRs)
	rsNames := map[string]string{}
	for _, d := range flattenDecls(outRs.Declarations) {
		rsNames[d.Kind+":"+d.Name] = d.Kind
	}
	if rsNames["struct:Engine"] == "" || rsNames["trait:Runnable"] == "" || (rsNames["func:start"] == "" && rsNames["method:start"] == "") ||
		rsNames["func:private_helper"] != "" || rsNames["method:private_helper"] != "" {
		t.Errorf("Rust exported decls unexpected: %+v", rsNames)
	}
	if _, hasPriv := rsNames["private_helper"]; hasPriv {
		t.Error("Rust private_helper should be filtered when exported_only=true")
	}
}

func TestCodeFindSymbolGoAST(t *testing.T) {
	root := t.TempDir()

	// File with comments and strings mentioning Widget (MUST NOT match!).
	writeTestFile(t, filepath.Join(root, "widget.go"), `package demo

// Widget is mentioned in a line comment.
/* Widget is mentioned in a block comment. */

type Widget struct {
	Name string
}

func NewWidget() *Widget {
	msg := "Widget in double-quoted string"
	raw := `+"`Widget in raw string`"+`
	_ = msg + raw
	return &Widget{Name: "ok"}
}
`)
	writeTestFile(t, filepath.Join(root, "use.go"), `package demo

func UseWidget(w *Widget) string {
	return w.Name
}
`)

	mod := newTestModule(t, root, 0)

	// Search all hits for Widget.
	resAll, _, _ := mod.handleCodeFindSymbol(context.Background(), nil, codeFindSymbolInput{
		Path:   root,
		Symbol: "Widget",
		Kind:   "all",
	})
	outAll := decodeResult[codeFindSymbolOutput](t, resAll)

	// Expected exact AST hits (excluding lines 3, 4, 11, 12 which are comments/strings),
	// definitions first, then references in file/line order.
	wantHits := []struct {
		file string
		line int
		kind string
	}{
		{"widget.go", 6, "def"},
		{"use.go", 3, "ref"},
		{"widget.go", 10, "ref"},
		{"widget.go", 14, "ref"},
	}
	if len(outAll.Hits) != len(wantHits) {
		t.Fatalf("expected %d AST hits (no comments/strings), got %d: %+v", len(wantHits), len(outAll.Hits), outAll.Hits)
	}
	for i, want := range wantHits {
		h := outAll.Hits[i]
		if h.File != want.file || h.Line != want.line || h.Kind != want.kind {
			t.Errorf("hit[%d] = %+v, want %+v", i, h, want)
		}
	}

	// Def-only filter.
	resDef, _, _ := mod.handleCodeFindSymbol(context.Background(), nil, codeFindSymbolInput{
		Path:   root,
		Symbol: "Widget",
		Kind:   "def",
	})
	outDef := decodeResult[codeFindSymbolOutput](t, resDef)
	if len(outDef.Hits) != 1 || outDef.Hits[0].File != "widget.go" || outDef.Hits[0].Line != 6 || outDef.Hits[0].Kind != "def" {
		t.Errorf("def-only hits = %+v, want single def at widget.go:6", outDef.Hits)
	}

	// Ref-only filter.
	resRef, _, _ := mod.handleCodeFindSymbol(context.Background(), nil, codeFindSymbolInput{
		Path:   root,
		Symbol: "Widget",
		Kind:   "ref",
	})
	outRef := decodeResult[codeFindSymbolOutput](t, resRef)
	if len(outRef.Hits) != 3 {
		t.Errorf("ref-only hits = %+v, want 3 refs", outRef.Hits)
	}

	// MaxHits truncation.
	resCap, _, _ := mod.handleCodeFindSymbol(context.Background(), nil, codeFindSymbolInput{
		Path:    root,
		Symbol:  "Widget",
		MaxHits: 2,
	})
	outCap := decodeResult[codeFindSymbolOutput](t, resCap)
	if len(outCap.Hits) != 2 || !outCap.Truncated || outCap.TotalHits != 4 {
		t.Errorf("expected 2 truncated hits of 4 total, got %+v", outCap)
	}
}

func TestCodeFindSymbolNonGo(t *testing.T) {
	root := t.TempDir()

	writeTestFile(t, filepath.Join(root, "svc.ts"), `// computeTotal comment should be ignored
export function computeTotal(items: number[]) {
  return items.reduce((a, b) => a + b, 0)
}
const computeTotalExtra = 1
const sum = computeTotal([1, 2, 3])
`)
	writeTestFile(t, filepath.Join(root, "node_modules", "ignored.ts"), `export function computeTotal() {}`)
	// Binary file containing symbol + NUL bytes should be skipped.
	writeTestFile(t, filepath.Join(root, "bin.ts"), "computeTotal\x00\x01\x02")

	mod := newTestModule(t, root, 0)
	res, _, _ := mod.handleCodeFindSymbol(context.Background(), nil, codeFindSymbolInput{
		Path:   root,
		Symbol: "computeTotal",
	})
	out := decodeResult[codeFindSymbolOutput](t, res)

	if len(out.Hits) != 2 {
		t.Fatalf("expected 2 hits (1 def, 1 ref; skipping comment, partial word, node_modules, binary), got %+v", out.Hits)
	}
	if out.Hits[0].Line != 2 || out.Hits[0].Kind != "def" {
		t.Errorf("hit[0] = %+v, want def at line 2", out.Hits[0])
	}
	if out.Hits[1].Line != 6 || out.Hits[1].Kind != "ref" {
		t.Errorf("hit[1] = %+v, want ref at line 6", out.Hits[1])
	}
}

func TestCodeToolsSecurityAndOutputTruncation(t *testing.T) {
	base := t.TempDir()
	allowed := filepath.Join(base, "allowed")
	outside := filepath.Join(base, "outside")
	writeTestFile(t, filepath.Join(allowed, "a.go"), "package a\nfunc Alpha() {}\nfunc Beta() {}\nfunc Gamma() {}\n")
	writeTestFile(t, filepath.Join(outside, "secret.go"), "package secret\nfunc Secret() {}\n")

	// Tiny max output budget to test response truncation.
	mod := newTestModule(t, allowed, 120)

	// All 3 tools must reject outside paths.
	if res, _, _ := mod.handleProjectMap(context.Background(), nil, projectMapInput{Path: outside}); !res.IsError {
		t.Error("project_map must reject outside path")
	}
	if res, _, _ := mod.handleCodeOutline(context.Background(), nil, codeOutlineInput{Path: filepath.Join(outside, "secret.go")}); !res.IsError {
		t.Error("code_outline must reject outside path")
	}
	if res, _, _ := mod.handleCodeFindSymbol(context.Background(), nil, codeFindSymbolInput{Path: outside, Symbol: "Secret"}); !res.IsError {
		t.Error("code_find_symbol must reject outside path")
	}

	// Output exceeding max_output_bytes must be truncated safely with notice.
	res, _, _ := mod.handleCodeOutline(context.Background(), nil, codeOutlineInput{Path: filepath.Join(allowed, "a.go")})
	if res.IsError {
		t.Fatalf("unexpected error: %s", resultText(t, res))
	}
	txt := resultText(t, res)
	if len(txt) > 120 || !strings.Contains(txt, "\n\n[truncated: returned ") {
		t.Errorf("expected output truncated to <=120 bytes with notice, got len=%d: %q", len(txt), txt)
	}
}

func TestProjectMapRespectsMaxDepth(t *testing.T) {
	root := t.TempDir()
	writeTestFile(t, filepath.Join(root, "README.md"), "# Workspace\n")
	writeTestFile(t, filepath.Join(root, "repo-a", "main.go"), "package main\n")
	writeTestFile(t, filepath.Join(root, "repo-a", "cmd", "srv", "main.go"), "package main\n")
	writeTestFile(t, filepath.Join(root, "repo-b", "deep", "nested", "secret.py"), "x = 1\n")

	mod := newTestModule(t, root, 0)
	res, _, _ := mod.handleProjectMap(context.Background(), nil, projectMapInput{
		Path:     root,
		MaxDepth: 1,
	})
	out := decodeResult[projectMapOutput](t, res)

	if !strings.Contains(out.Tree, "repo-a/") || !strings.Contains(out.Tree, "README.md") {
		t.Errorf("max_depth=1 should include immediate children, got:\n%s", out.Tree)
	}
	if strings.Contains(out.Tree, "main.go") || strings.Contains(out.Tree, "secret.py") {
		t.Errorf("max_depth=1 must not descend into nested files, got:\n%s", out.Tree)
	}
	for _, lang := range out.Languages {
		if lang.Extension == ".go" || lang.Extension == ".py" {
			t.Errorf("max_depth=1 over-scanned nested subdirectories into languages: %+v", out.Languages)
		}
	}
	if len(out.EntryPoints) != 0 {
		t.Errorf("max_depth=1 should not find nested entry points, got %v", out.EntryPoints)
	}
}

func TestUTF8SafeSignatureAndSnippetTruncation(t *testing.T) {
	root := t.TempDir()
	longChinese := strings.Repeat("中文参数说明🔥", 40) // > 700 bytes of multi-byte UTF-8

	tsFile := filepath.Join(root, "unicode.ts")
	writeTestFile(t, tsFile, "export function processUnicode(label = \""+longChinese+"\") {\n"+
		"  const targetSymbol = \""+longChinese+"\"\n"+
		"  return targetSymbol\n"+
		"}\n")

	mod := newTestModule(t, root, 0)

	// Verify code_outline signature truncation produces valid UTF-8.
	resOut, _, _ := mod.handleCodeOutline(context.Background(), nil, codeOutlineInput{Path: tsFile})
	out := decodeResult[fileOutline](t, resOut)
	if len(out.Declarations) == 0 {
		t.Fatal("expected at least 1 declaration")
	}
	sig := out.Declarations[0].Signature
	if !utf8.ValidString(sig) {
		t.Fatalf("truncated signature is not valid UTF-8: %q", sig)
	}
	if len(sig) > maxSignatureChars || !strings.HasSuffix(sig, "...") {
		t.Errorf("expected truncated signature <= %d bytes ending with '...', got len=%d: %q", maxSignatureChars, len(sig), sig)
	}

	// Verify code_find_symbol snippet truncation produces valid UTF-8.
	resSym, _, _ := mod.handleCodeFindSymbol(context.Background(), nil, codeFindSymbolInput{
		Path:   tsFile,
		Symbol: "targetSymbol",
	})
	symOut := decodeResult[codeFindSymbolOutput](t, resSym)
	if len(symOut.Hits) == 0 {
		t.Fatal("expected hits for targetSymbol")
	}
	snip := symOut.Hits[0].Snippet
	if !utf8.ValidString(snip) {
		t.Fatalf("truncated snippet is not valid UTF-8: %q", snip)
	}
	if len(snip) > maxSnippetChars || !strings.HasSuffix(snip, "...") {
		t.Errorf("expected truncated snippet <= %d bytes ending with '...', got len=%d: %q", maxSnippetChars, len(snip), snip)
	}
}

// flattenDecls lists nested declarations depth-first so assertions work for
// both the flat heuristic outline and the nested syntax outline.
func flattenDecls(ds []outlineDecl) []outlineDecl {
	var out []outlineDecl
	for _, d := range ds {
		out = append(out, d)
		out = append(out, flattenDecls(d.Children)...)
	}
	return out
}
