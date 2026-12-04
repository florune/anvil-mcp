package files

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/florune/anvil-mcp/internal/syntax"
)

func TestFileReadSymbolGo(t *testing.T) {
	m, root := newMod(t)
	put(t, filepath.Join(root, "svc.go"), []byte("package svc\n\ntype Guard struct{}\n\n// Resolve checks a path.\nfunc (g *Guard) Resolve(p string) string {\n\treturn p\n}\n\nfunc Other() {}\n\nfunc (s *Store) Resolve() {}\n"))

	res, _, _ := m.handleFileRead(bg, nil, fileReadInput{Path: "svc.go", Symbol: "Guard.Resolve"})
	out := text(t, res)
	if res.IsError || !strings.Contains(out, "[symbol Guard.Resolve: method, lines 5-8]") || !strings.Contains(out, "6\tfunc (g *Guard) Resolve") ||
		strings.Contains(out, "Other") {
		t.Fatalf("symbol read:\n%s", out)
	}

	res, _, _ = m.handleFileRead(bg, nil, fileReadInput{Path: "svc.go", Symbol: "Resolve"})
	if !res.IsError || !strings.Contains(text(t, res), "matches 2 declarations") || !strings.Contains(text(t, res), "ClassName.method") {
		t.Fatalf("ambiguous symbol: %s", text(t, res))
	}
	res, _, _ = m.handleFileRead(bg, nil, fileReadInput{Path: "svc.go", Symbol: "Othr"})
	if !res.IsError || !strings.Contains(text(t, res), "closest declarations: Other") {
		t.Fatalf("missing symbol hint: %s", text(t, res))
	}
	res, _, _ = m.handleFileRead(bg, nil, fileReadInput{Paths: []string{"svc.go", "svc.go"}, Symbol: "Other"})
	if !res.IsError {
		t.Fatal("symbol with several paths must be rejected")
	}
}

func TestFileReadSymbolTreeSitter(t *testing.T) {
	if !syntax.Available("csharp") {
		t.Skip("built without cgo: no tree-sitter")
	}
	m, root := newMod(t)
	src := "namespace Demo\n{\n    public class UserService\n    {\n        public bool Login(string name,\n            string pwd)\n        {\n            return true;\n        }\n\n        public void Logout() {}\n    }\n}\n"
	put(t, filepath.Join(root, "UserService.cs"), append([]byte{0xEF, 0xBB, 0xBF}, []byte(strings.ReplaceAll(src, "\n", "\r\n"))...))
	res, _, _ := m.handleFileRead(bg, nil, fileReadInput{Path: "UserService.cs", Symbol: "UserService.Login"})
	out := text(t, res)
	if res.IsError || !strings.Contains(out, "lines 5-9]") || !strings.Contains(out, "9\t        }") || strings.Contains(out, "Logout") {
		t.Fatalf("csharp symbol read:\n%s", out)
	}
}
