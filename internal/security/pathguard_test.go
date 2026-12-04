package security

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestNewGuardValidationAndDedup(t *testing.T) {
	tmp := t.TempDir()
	filePath := filepath.Join(tmp, "not-a-dir.txt")
	if err := os.WriteFile(filePath, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := NewGuard(nil); err == nil {
		t.Error("expected error for nil roots")
	}
	if _, err := NewGuard([]string{""}); err == nil {
		t.Error("expected error for empty root")
	}
	if _, err := NewGuard([]string{"bad\x00path"}); err == nil {
		t.Error("expected error for NUL byte root")
	}
	if _, err := NewGuard([]string{filePath}); err == nil {
		t.Error("expected error when root is a regular file")
	}

	// Deduplication (including drive-letter case difference on Windows).
	alt := tmp
	if runtime.GOOS == "windows" && len(tmp) >= 2 && tmp[1] == ':' {
		alt = strings.ToLower(tmp[:1]) + tmp[1:]
	}
	g, err := NewGuard([]string{tmp, alt})
	if err != nil {
		t.Fatalf("NewGuard failed: %v", err)
	}
	roots := g.AllowedRoots()
	if len(roots) != 1 {
		t.Fatalf("expected 1 deduplicated root, got %v", roots)
	}

	// Verify defensive copy.
	roots[0] = "mutated"
	if g.AllowedRoots()[0] == "mutated" {
		t.Error("AllowedRoots returned mutable backing slice")
	}
}

func TestResolveExistingBoundariesAndTraversal(t *testing.T) {
	base := t.TempDir()
	allowed := filepath.Join(base, "workspace")
	evilPrefix := filepath.Join(base, "workspace-evil")
	evilSuffix := filepath.Join(base, "workspace2")
	outside := filepath.Join(base, "outside")

	for _, d := range []string{
		filepath.Join(allowed, "sub"),
		evilPrefix,
		evilSuffix,
		outside,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	insideFile := filepath.Join(allowed, "sub", "hello.txt")
	evilPrefixFile := filepath.Join(evilPrefix, "secret.txt")
	evilSuffixFile := filepath.Join(evilSuffix, "secret.txt")
	outsideFile := filepath.Join(outside, "secret.txt")
	for _, f := range []string{insideFile, evilPrefixFile, evilSuffixFile, outsideFile} {
		if err := os.WriteFile(f, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	g, err := NewGuard([]string{allowed})
	if err != nil {
		t.Fatalf("NewGuard failed: %v", err)
	}

	// Exact root is allowed.
	if _, err := g.ResolveExisting(allowed); err != nil {
		t.Errorf("exact root should be allowed: %v", err)
	}

	// Inside file is allowed.
	got, err := g.ResolveExisting(insideFile)
	if err != nil {
		t.Fatalf("inside file should be allowed: %v", err)
	}
	if !strings.HasSuffix(strings.ToLower(got), strings.ToLower(filepath.Join("workspace", "sub", "hello.txt"))) {
		t.Errorf("unexpected resolved path %q", got)
	}

	// Internal .. staying inside root is allowed.
	internalDotDot := filepath.Join(allowed, "sub", "..", "sub", "hello.txt")
	if _, err := g.ResolveExisting(internalDotDot); err != nil {
		t.Errorf("internal .. staying in root should be allowed: %v", err)
	}

	// Windows case-insensitivity and slash normalization.
	if runtime.GOOS == "windows" {
		lowerDrive := strings.ToLower(insideFile[:1]) + strings.ToUpper(insideFile[1:])
		if _, err := g.ResolveExisting(lowerDrive); err != nil {
			t.Errorf("Windows case-insensitive path %q should be allowed: %v", lowerDrive, err)
		}
		forwardSlash := filepath.ToSlash(insideFile)
		if _, err := g.ResolveExisting(forwardSlash); err != nil {
			t.Errorf("Windows forward-slash path %q should be allowed: %v", forwardSlash, err)
		}
		adsPath := insideFile + ":hidden"
		if _, err := g.ResolveExisting(adsPath); err == nil {
			t.Errorf("Windows ADS path %q should be rejected", adsPath)
		}
	}

	// Prefix tricks and traversal escapes MUST be rejected with ErrPathOutsideRoots.
	blockedCases := []struct {
		name string
		path string
	}{
		{"prefix-dash", evilPrefixFile},
		{"prefix-digit", evilSuffixFile},
		{"outside-direct", outsideFile},
		{"dotdot-escape", filepath.Join(allowed, "sub", "..", "..", "outside", "secret.txt")},
		{"dotdot-prefix-trick", filepath.Join(allowed, "..", "workspace-evil", "secret.txt")},
	}
	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := g.ResolveExisting(tc.path); !errors.Is(err, ErrPathOutsideRoots) {
				t.Errorf("ResolveExisting(%q) err = %v, want ErrPathOutsideRoots", tc.path, err)
			}
		})
	}

	// Non-existent file, empty path, and NUL byte MUST fail.
	if _, err := g.ResolveExisting(filepath.Join(allowed, "missing.txt")); err == nil {
		t.Error("expected error for non-existent file")
	}
	if _, err := g.ResolveExisting(""); err == nil {
		t.Error("expected error for empty path")
	}
	if _, err := g.ResolveExisting(insideFile + "\x00.txt"); err == nil {
		t.Error("expected error for NUL byte path")
	}
}

func TestResolveForWrite(t *testing.T) {
	base := t.TempDir()
	allowed := filepath.Join(base, "workspace")
	evilPrefix := filepath.Join(base, "workspace-evil")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(evilPrefix, 0o755); err != nil {
		t.Fatal(err)
	}

	g, err := NewGuard([]string{allowed})
	if err != nil {
		t.Fatalf("NewGuard failed: %v", err)
	}

	// Non-existent leaf file in existing dir.
	leaf := filepath.Join(allowed, "new.txt")
	resolved, err := g.ResolveForWrite(leaf)
	if err != nil {
		t.Fatalf("ResolveForWrite(%q) failed: %v", leaf, err)
	}
	if !strings.HasSuffix(strings.ToLower(resolved), "new.txt") {
		t.Errorf("unexpected resolved write path %q", resolved)
	}

	// Non-existent nested directories + leaf file.
	nested := filepath.Join(allowed, "a", "b", "c", "deep.txt")
	if _, err := g.ResolveForWrite(nested); err != nil {
		t.Fatalf("ResolveForWrite(%q) failed: %v", nested, err)
	}

	// Prefix trick on write target must be rejected.
	if _, err := g.ResolveForWrite(filepath.Join(evilPrefix, "pwn.txt")); !errors.Is(err, ErrPathOutsideRoots) {
		t.Errorf("expected ErrPathOutsideRoots for prefix trick write, got %v", err)
	}

	// Traversal escape on write target must be rejected.
	if _, err := g.ResolveForWrite(filepath.Join(allowed, "a", "..", "..", "outside", "pwn.txt")); !errors.Is(err, ErrPathOutsideRoots) {
		t.Errorf("expected ErrPathOutsideRoots for .. traversal write, got %v", err)
	}

	// NUL byte must be rejected.
	if _, err := g.ResolveForWrite(filepath.Join(allowed, "bad\x00.txt")); err == nil {
		t.Error("expected error for NUL byte write path")
	}

	// Windows ADS on write target must be rejected.
	if runtime.GOOS == "windows" {
		if _, err := g.ResolveForWrite(filepath.Join(allowed, "file.txt:ads")); err == nil {
			t.Error("expected error for Windows ADS write path")
		}
	}
}

func TestSymlinkEscapeBlocked(t *testing.T) {
	base := t.TempDir()
	allowed := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	outsideFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Try creating a symlink; on Windows without Developer Mode / Administrator this may fail.
	fileLink := filepath.Join(allowed, "escape-file.txt")
	if err := os.Symlink(outsideFile, fileLink); err != nil {
		t.Skipf("symlink creation unavailable in this environment: %v", err)
	}

	dirLink := filepath.Join(allowed, "escape-dir")
	if err := os.Symlink(outside, dirLink); err != nil {
		t.Skipf("directory symlink creation unavailable in this environment: %v", err)
	}

	danglingLink := filepath.Join(allowed, "dangling-escape.txt")
	if err := os.Symlink(filepath.Join(outside, "nonexistent.txt"), danglingLink); err != nil {
		t.Skipf("dangling symlink creation unavailable in this environment: %v", err)
	}

	// Also create a valid internal symlink that stays inside allowed.
	internalTarget := filepath.Join(allowed, "real.txt")
	if err := os.WriteFile(internalTarget, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	internalLink := filepath.Join(allowed, "internal-link.txt")
	if err := os.Symlink(internalTarget, internalLink); err != nil {
		t.Fatalf("create internal symlink: %v", err)
	}

	g, err := NewGuard([]string{allowed})
	if err != nil {
		t.Fatalf("NewGuard failed: %v", err)
	}

	if _, err := g.ResolveExisting(internalLink); err != nil {
		t.Errorf("internal symlink should be allowed: %v", err)
	}
	if _, err := g.ResolveExisting(fileLink); !errors.Is(err, ErrPathOutsideRoots) {
		t.Errorf("file symlink escape should fail with ErrPathOutsideRoots, got %v", err)
	}
	if _, err := g.ResolveExisting(filepath.Join(dirLink, "secret.txt")); !errors.Is(err, ErrPathOutsideRoots) {
		t.Errorf("dir symlink escape should fail with ErrPathOutsideRoots, got %v", err)
	}
	if _, err := g.ResolveForWrite(filepath.Join(dirLink, "new-file.txt")); !errors.Is(err, ErrPathOutsideRoots) {
		t.Errorf("write through dir symlink escape should fail with ErrPathOutsideRoots, got %v", err)
	}
	if _, err := g.ResolveForWrite(danglingLink); err == nil {
		t.Error("write through dangling symlink must be rejected")
	}
}
