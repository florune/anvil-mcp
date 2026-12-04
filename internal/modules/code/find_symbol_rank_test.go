package code

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestFindSymbolRankingTestsAndEnclosing(t *testing.T) {
	root := t.TempDir()
	// Many references in a file that sorts before the definition.
	var refs strings.Builder
	refs.WriteString("package app\n\nfunc a() {\n")
	for i := 0; i < 30; i++ {
		refs.WriteString("\tLoad()\n")
	}
	refs.WriteString("}\n")
	writeTestFile(t, filepath.Join(root, "a_callers.go"), refs.String())
	writeTestFile(t, filepath.Join(root, "z_loader.go"), "package app\n\ntype S struct{}\n\nfunc Load() {}\n\nfunc (s *S) Run() { Load() }\n")
	writeTestFile(t, filepath.Join(root, "loader_test.go"), "package app\n\nfunc TestLoad() { Load() }\n")

	mod := newTestModule(t, root, 0)
	find := func(in codeFindSymbolInput) codeFindSymbolOutput {
		t.Helper()
		in.Path = root
		res, _, _ := mod.handleCodeFindSymbol(context.Background(), nil, in)
		return decodeResult[codeFindSymbolOutput](t, res)
	}

	out := find(codeFindSymbolInput{Symbol: "Load", MaxHits: 3})
	if !out.Truncated || out.Hits[0].Kind != "def" || out.Hits[0].File != "z_loader.go" || out.Defs != 1 || out.Refs != 32 {
		t.Fatalf("definition must come first even when truncated: %+v", out)
	}
	if out.Hits[1].In != "func a" {
		t.Errorf("enclosing function missing: %+v", out.Hits[1])
	}

	out = find(codeFindSymbolInput{Symbol: "Load"})
	last := out.Hits[len(out.Hits)-1]
	if !last.Test || last.File != "loader_test.go" || last.In != "func TestLoad" {
		t.Errorf("test references must come last: %+v", last)
	}
	var sawMethod bool
	for _, h := range out.Hits {
		if h.In == "method (*S).Run" {
			sawMethod = true
		}
	}
	if !sawMethod {
		t.Errorf("method receiver label missing: %+v", out.Hits)
	}

	out = find(codeFindSymbolInput{Symbol: "Load", ExcludeTests: true})
	for _, h := range out.Hits {
		if h.Test {
			t.Fatalf("exclude_tests returned a test hit: %+v", h)
		}
	}

	out = find(codeFindSymbolInput{Symbol: "load"})
	if out.TotalHits != 0 || len(out.Hints) == 0 || !strings.Contains(out.Hints[0], "ignore_case") {
		t.Errorf("zero-hit hint missing: %+v", out)
	}
	writeTestFile(t, filepath.Join(root, "sub", "only_ref.go"), "package sub\n\nfunc b() { External() }\n")
	res, _, _ := mod.handleCodeFindSymbol(context.Background(), nil, codeFindSymbolInput{Path: filepath.Join(root, "sub"), Symbol: "External"})
	o := decodeResult[codeFindSymbolOutput](t, res)
	if o.Defs != 0 || len(o.Hints) == 0 || !strings.Contains(o.Hints[0], "definition is outside") {
		t.Errorf("refs-only hint missing: %+v", o)
	}
}

func TestIsTestFile(t *testing.T) {
	for p, want := range map[string]bool{
		"pkg/a_test.go": true, "web/src/a.spec.ts": true, "web/src/a.test.js": true, "tests/x.py": true,
		"app/test_api.py": true, "src/__tests__/b.tsx": true, "Api.Tests/UserTests.cs": true,
		"pkg/a.go": false, "src/latest.ts": false, "contest/x.go": false,
	} {
		if got := isTestFile(p); got != want {
			t.Errorf("isTestFile(%q) = %v, want %v", p, got, want)
		}
	}
}
