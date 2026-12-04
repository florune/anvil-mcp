//go:build cgo

package syntax

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestRealWorldOutlines parses every supported source file under
// ANVIL_REALWORLD_DIR, checks basic invariants and reports throughput.
func TestRealWorldOutlines(t *testing.T) {
	dir := os.Getenv("ANVIL_REALWORLD_DIR")
	if dir == "" {
		t.Skip("set ANVIL_REALWORLD_DIR to run")
	}
	skip := map[string]bool{"node_modules": true, ".git": true, "vendor": true, "target": true, "obj": true, "bin": true, "dist": true, ".gomodcache": true}
	perLang := map[string][3]int{} // files, decls, symbol mismatches
	var total time.Duration
	slowest, slowestFile := time.Duration(0), ""
	files := 0
	var problems []string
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
		lang := LangForPath(p)
		if lang == "" || lang == "go" || files >= 20000 {
			return nil
		}
		info, _ := d.Info()
		if info == nil || info.Size() > 1<<20 {
			return nil
		}
		src, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		files++
		start := time.Now()
		decls, err := Outline(lang, src)
		el := time.Since(start)
		total += el
		if el > slowest {
			slowest, slowestFile = el, p
		}
		if err != nil {
			problems = append(problems, p+": "+err.Error())
			return nil
		}
		st := perLang[lang]
		st[0]++
		flat := Flatten(decls)
		st[1] += len(flat)
		lines := strings.Count(string(src), "\n") + 1
		for _, dcl := range flat {
			if dcl.StartLine < 1 || dcl.EndLine < dcl.StartLine || dcl.EndLine > lines+1 {
				problems = append(problems, p+": bad range for "+dcl.Name)
				break
			}
		}
		// The first named declaration must be found as a def by FindSymbol.
		for _, dcl := range flat {
			if dcl.Name == "" || strings.ContainsAny(dcl.Name, " :.<>(") || dcl.Kind == "impl" {
				continue
			}
			hits, err := FindSymbol(lang, src, dcl.Name, false)
			ok := false
			for _, h := range hits {
				if h.Kind == "def" && h.Line >= dcl.StartLine && h.Line <= dcl.EndLine {
					ok = true
				}
			}
			if err != nil || !ok {
				st[2]++
				if len(problems) < 40 {
					problems = append(problems, p+": def of "+dcl.Kind+" "+dcl.Name+" not found by FindSymbol")
				}
			}
			break
		}
		perLang[lang] = st
		return nil
	})
	langs := make([]string, 0, len(perLang))
	for l := range perLang {
		langs = append(langs, l)
	}
	sort.Strings(langs)
	for _, l := range langs {
		s := perLang[l]
		t.Logf("%-11s files=%-6d decls=%-7d def-mismatch=%d", l, s[0], s[1], s[2])
	}
	if files > 0 {
		t.Logf("files=%d total=%s avg=%s slowest=%s (%s)", files, total.Round(time.Millisecond), (total / time.Duration(files)).Round(time.Microsecond), slowest.Round(time.Millisecond), slowestFile)
	}
	for i, p := range problems {
		if i >= 40 {
			break
		}
		t.Log("problem:", p)
	}
}
