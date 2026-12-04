package textenc

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var textExts = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".vue": true, ".py": true, ".rs": true, ".cs": true,
	".java": true, ".kt": true, ".c": true, ".h": true, ".cpp": true, ".hpp": true, ".json": true, ".yaml": true,
	".yml": true, ".toml": true, ".ini": true, ".md": true, ".txt": true, ".xml": true, ".csproj": true, ".sln": true,
	".bat": true, ".cmd": true, ".ps1": true, ".sql": true, ".html": true, ".css": true, ".scss": true, ".lua": true,
	".properties": true, ".csv": true, ".rc": true, ".def": true, ".log": true,
}

// TestRealWorldRoundTrip decodes and re-encodes every small file under
// ANVIL_REALWORLD_DIR and reports files that would not survive an edit.
func TestRealWorldRoundTrip(t *testing.T) {
	dir := os.Getenv("ANVIL_REALWORLD_DIR")
	if dir == "" {
		t.Skip("set ANVIL_REALWORLD_DIR to run")
	}
	skip := map[string]bool{"node_modules": true, ".git": true, "vendor": true, "target": true, "obj": true, "bin": true}
	counts := map[string]int{}
	var failures []string
	visitedFiles := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skip[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !textExts[strings.ToLower(filepath.Ext(p))] || visitedFiles >= 30000 {
			return nil
		}
		visitedFiles++
		info, _ := d.Info()
		if info == nil || info.Size() > 512*1024 {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		_, inf, err := Decode(data)
		if errors.Is(err, ErrBinary) {
			counts["binary"]++
			return nil
		}
		key := inf.Encoding
		if inf.BOM {
			key += "-bom"
		}
		counts[key]++
		if !RoundTrips(data) {
			counts["no-roundtrip"]++
			if len(failures) < 15 {
				failures = append(failures, p+" ("+inf.Label()+")")
			}
		}
		return nil
	})
	t.Logf("counts: %v", counts)
	for _, f := range failures {
		t.Logf("no round trip: %s", f)
	}
}
