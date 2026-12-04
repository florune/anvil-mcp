package structured

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRealWorldSurgicalPatches walks a directory of real projects and, for every
// JSON/TOML file, sets and deletes every path, checking each result against the
// decode/modify oracle. Opt-in: set ANVIL_REALWORLD_DIR (e.g. D:\workspace).
func TestRealWorldSurgicalPatches(t *testing.T) {
	dir := os.Getenv("ANVIL_REALWORLD_DIR")
	if dir == "" {
		t.Skip("set ANVIL_REALWORLD_DIR to run")
	}
	skipDirs := map[string]bool{"node_modules": true, ".git": true, "vendor": true, "target": true, "dist": true, "bin": true, "obj": true}
	files, paths, tomlFallbacks := 0, 0, 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		format := map[string]string{".json": "json", ".toml": "toml"}[ext]
		if format == "" {
			return nil
		}
		info, _ := d.Info()
		if info == nil || info.Size() > 64*1024 {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		doc, err := parseStructured(src, format)
		if err != nil {
			return nil // not our concern: invalid source file
		}
		files++
		all := collectPaths(doc, "")
		if len(all) > 60 {
			all = all[:60]
		}
		for _, q := range all {
			toks, err := parsePathExpr(q)
			if err != nil || hasSpecialKey(toks) {
				continue
			}
			paths++
			for _, c := range []struct {
				val any
				del bool
			}{{del: true}, {val: "anvil-test"}, {val: int64(7)}} {
				expected, deleted, err := expectedPatchedDoc(src, format, toks, c.val, c.del)
				if err != nil || (c.del && !deleted) {
					continue
				}
				var got []byte
				if format == "json" {
					got, _, err = patchJSONSurgical(src, toks, c.val, c.del)
					if err != nil {
						t.Errorf("%s %q del=%v: %v", p, q, c.del, err)
						continue
					}
				} else {
					got, err = patchTOMLSurgical(src, toks, c.val, c.del)
					if err != nil {
						tomlFallbacks++
						continue
					}
				}
				if ok, err := semanticallyEqual(got, format, expected); err != nil || !ok {
					if format == "toml" {
						tomlFallbacks++ // handler would fall back to rewrite
						continue
					}
					t.Errorf("%s %q del=%v: semantic mismatch (err=%v)", p, q, c.del, err)
				}
			}
		}
		return nil
	})
	t.Logf("files=%d paths=%d toml_fallbacks=%d", files, paths, tomlFallbacks)
}

// hasSpecialKey skips keys that the simple path syntax cannot round-trip
// (dots, brackets, quotes inside key names).
func hasSpecialKey(toks []pathToken) bool {
	for _, t := range toks {
		if t.kind == tokKey && strings.ContainsAny(t.key, ".[]\"'*") {
			return true
		}
	}
	return false
}
