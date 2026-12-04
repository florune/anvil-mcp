package security

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRelativePathsResolveAgainstBaseNotCWD(t *testing.T) {
	root := t.TempDir()
	proj := filepath.Join(root, "proj")
	if err := os.MkdirAll(filepath.Join(proj, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "src", "main.go"), []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}
	g, err := NewGuard([]string{root})
	if err != nil {
		t.Fatal(err)
	}

	// Default base = first root.
	if got, err := g.ResolveExisting("proj/src/main.go"); err != nil || !strings.HasSuffix(got, filepath.Join("proj", "src", "main.go")) {
		t.Fatalf("default base: got %q err %v", got, err)
	}

	g.SetBase(proj)
	got, err := g.ResolveExisting(`src\main.go`)
	if err != nil || !strings.HasSuffix(got, filepath.Join("proj", "src", "main.go")) {
		t.Fatalf("project base: got %q err %v", got, err)
	}

	// Base outside allowed roots falls back to the first root.
	g.SetBase(os.TempDir())
	if !strings.EqualFold(g.Base(), g.AllowedRoots()[0]) && !strings.HasPrefix(strings.ToLower(os.TempDir()), strings.ToLower(root)) {
		t.Fatalf("base outside roots should fall back, got %q", g.Base())
	}

	// Quoted input is accepted.
	g.SetBase(proj)
	if _, err := g.ResolveExisting(`"src/main.go"`); err != nil {
		t.Fatalf("quoted path: %v", err)
	}
}

func TestNotExistErrorSuggestsSimilarNames(t *testing.T) {
	root := t.TempDir()
	for _, n := range []string{"config.yaml", "config.example.yaml", "README.md"} {
		if err := os.WriteFile(filepath.Join(root, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g, err := NewGuard([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.ResolveExisting("config.yml")
	if err == nil || !errors.Is(err, ErrPathNotFound) {
		t.Fatalf("expected ErrPathNotFound, got %v", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "did you mean") || !strings.Contains(msg, "config.yaml") {
		t.Fatalf("missing suggestion: %s", msg)
	}
	if !strings.Contains(msg, "relative paths resolve against") {
		t.Fatalf("missing base hint: %s", msg)
	}

	// Missing intermediate directory: suggestions come from the deepest existing dir.
	if err := os.Mkdir(filepath.Join(root, "internal"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = g.ResolveExisting(filepath.Join(root, "internl", "x.go"))
	if err == nil || !strings.Contains(err.Error(), "internal") {
		t.Fatalf("expected suggestion for misspelled dir, got %v", err)
	}
}

func TestMSYSPathConversion(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows only")
	}
	cases := map[string]string{
		"/d/workspace/a.go":    `D:\workspace\a.go`,
		"/mnt/c/Users":         `C:\Users`,
		"/d":                   `D:\`,
		`C:\already\windows`:   `C:\already\windows`,
		"relative/path":        "relative/path",
		"/data/not-a-drive":    "/data/not-a-drive",
		"/dd/also-not-a-drive": "/dd/also-not-a-drive",
	}
	for in, want := range cases {
		if got := msysToWindows(in); got != want {
			t.Errorf("msysToWindows(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOutsideRootsErrorListsRoots(t *testing.T) {
	root := t.TempDir()
	g, err := NewGuard([]string{filepath.Join(root, "a")})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = g.ResolveExisting(filepath.Join(root, "b"))
	if err == nil || !errors.Is(err, ErrPathOutsideRoots) || !strings.Contains(err.Error(), "allowed roots:") {
		t.Fatalf("expected outside-roots error listing roots, got %v", err)
	}
}
