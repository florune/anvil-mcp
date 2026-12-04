package execops

import (
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// diagnostic is one compiler/linter/test problem.
type diagnostic struct {
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	Col      int    `json:"col,omitempty"`
	Severity string `json:"severity"` // error, warning, note
	Code     string `json:"code,omitempty"`
	Message  string `json:"message"`
	Source   string `json:"source"` // go, tsc, eslint, msbuild, rustc, javac, pytest, python, gcc, generic
}

var (
	reGo         = regexp.MustCompile(`^(?:vet(?:\.exe)?: )?(\S[^:]*?\.go):(\d+):(?:(\d+):)? (.+)$`)
	reGoTestRun  = regexp.MustCompile(`^--- FAIL: (\S+)`)
	reGoPanic    = regexp.MustCompile(`^panic: (.+)$`)
	reTscParen   = regexp.MustCompile(`^(.+?)\((\d+),(\d+)\): (error|warning) (TS\d+): (.+)$`)
	reTscPretty  = regexp.MustCompile(`^(.+?):(\d+):(\d+) - (error|warning) (TS\d+): (.+)$`)
	reMSBuild    = regexp.MustCompile(`^\s*(.+?)\((\d+)(?:,(\d+))?(?:,\d+,\d+)?\): (error|warning) ([A-Z]{1,4}\d+): (.+?)(?: \[[^\]]+\])?$`)
	reRustHead   = regexp.MustCompile(`^(error|warning)(?:\[(E\d+)\])?: (.+)$`)
	reRustLoc    = regexp.MustCompile(`^\s*--> (.+?):(\d+):(\d+)$`)
	reMaven      = regexp.MustCompile(`^\[(ERROR|WARNING)\] (.+?\.(?:java|kt|scala)):\[(\d+),(\d+)\] (.+)$`)
	reJavac      = regexp.MustCompile(`^(.+?\.java):(\d+): (error|warning): (.+)$`)
	rePyFailed   = regexp.MustCompile(`^FAILED (\S+?)(?:::(\S+))? - (.+)$`)
	rePyErrLoc   = regexp.MustCompile(`^(\S+\.py):(\d+): (\w+(?:Error|Exception|Failed|Warning)\b.*)$`)
	rePyTrace    = regexp.MustCompile(`^\s*File "(.+?)", line (\d+)`)
	rePyExc      = regexp.MustCompile(`^(\w+(?:\.\w+)*(?:Error|Exception|Exit|Interrupt))(?:: (.*))?$`)
	reGCC        = regexp.MustCompile(`^(.+?):(\d+):(\d+): (fatal error|error|warning|note): (.+)$`)
	reESLintFile = regexp.MustCompile(`^([A-Za-z]:[\\/].+|/.+|\S+\.(?:[jt]sx?|vue|mjs|cjs))$`)
	reESLintRow  = regexp.MustCompile(`^\s+(\d+):(\d+)\s+(error|warning)\s+(.+?)\s{2,}(\S+)$`)
	reGeneric    = regexp.MustCompile(`^(\S[^:\n]*?\.[A-Za-z0-9]{1,6}):(\d+):(?:(\d+):)?\s*(?:(error|warning|note)\s*:?\s*)?(.+)$`)
)

// parseDiagnostics extracts diagnostics from combined tool output.
func parseDiagnostics(out, cwd string) []diagnostic {
	lines := strings.Split(strings.ReplaceAll(out, "\r\n", "\n"), "\n")
	var diags []diagnostic
	add := func(d diagnostic) {
		d.Message = strings.TrimSpace(d.Message)
		if d.Message == "" {
			return
		}
		d.File = cleanPath(d.File, cwd)
		diags = append(diags, d)
	}
	eslintFile := ""
	goTest := ""
	for i := 0; i < len(lines); i++ {
		l := strings.TrimRight(lines[i], " \t")
		t := strings.TrimSpace(l)
		if t == "" {
			eslintFile = ""
			continue
		}
		if m := reGoTestRun.FindStringSubmatch(t); m != nil {
			goTest = m[1]
			continue
		}
		if m := reTscParen.FindStringSubmatch(t); m != nil {
			add(diagnostic{File: m[1], Line: atoi(m[2]), Col: atoi(m[3]), Severity: m[4], Code: m[5], Message: m[6], Source: "tsc"})
			continue
		}
		if m := reTscPretty.FindStringSubmatch(t); m != nil {
			add(diagnostic{File: m[1], Line: atoi(m[2]), Col: atoi(m[3]), Severity: m[4], Code: m[5], Message: m[6], Source: "tsc"})
			continue
		}
		if m := reMSBuild.FindStringSubmatch(l); m != nil {
			add(diagnostic{File: m[1], Line: atoi(m[2]), Col: atoi(m[3]), Severity: m[4], Code: m[5], Message: m[6], Source: "msbuild"})
			continue
		}
		if m := reMaven.FindStringSubmatch(t); m != nil {
			add(diagnostic{File: m[2], Line: atoi(m[3]), Col: atoi(m[4]), Severity: strings.ToLower(m[1]), Message: m[5], Source: "javac"})
			continue
		}
		if m := reJavac.FindStringSubmatch(t); m != nil {
			add(diagnostic{File: m[1], Line: atoi(m[2]), Severity: m[3], Message: m[4], Source: "javac"})
			continue
		}
		if m := reRustHead.FindStringSubmatch(t); m != nil && !strings.HasPrefix(t, "error: could not compile") && !strings.HasPrefix(t, "warning: `") {
			d := diagnostic{Severity: m[1], Code: m[2], Message: m[3], Source: "rustc"}
			for j := i + 1; j < len(lines) && j <= i+4; j++ {
				if lm := reRustLoc.FindStringSubmatch(lines[j]); lm != nil {
					d.File, d.Line, d.Col = lm[1], atoi(lm[2]), atoi(lm[3])
					i = j
					break
				}
			}
			// Skip cargo's summary lines ("aborting due to 2 previous errors", "generated 3 warnings").
			if !strings.Contains(m[3], "aborting due to") && !strings.Contains(m[3], " generated ") {
				add(d)
			}
			continue
		}
		if m := rePyFailed.FindStringSubmatch(t); m != nil {
			add(diagnostic{File: m[1], Severity: "error", Code: m[2], Message: m[3], Source: "pytest"})
			continue
		}
		if m := rePyErrLoc.FindStringSubmatch(t); m != nil {
			add(diagnostic{File: m[1], Line: atoi(m[2]), Severity: "error", Message: m[3], Source: "pytest"})
			continue
		}
		if strings.HasPrefix(t, "Traceback (most recent call last):") {
			// Report the innermost frame together with the exception line.
			file, line := "", 0
			j := i + 1
			for ; j < len(lines); j++ {
				if fm := rePyTrace.FindStringSubmatch(lines[j]); fm != nil {
					file, line = fm[1], atoi(fm[2])
					continue
				}
				if em := rePyExc.FindStringSubmatch(strings.TrimSpace(lines[j])); em != nil {
					add(diagnostic{File: file, Line: line, Severity: "error", Code: em[1], Message: em[1] + ": " + em[2], Source: "python"})
					break
				}
			}
			i = j
			continue
		}
		if m := reGCC.FindStringSubmatch(t); m != nil && !strings.HasSuffix(m[1], ".go") {
			sev := m[4]
			if sev == "fatal error" {
				sev = "error"
			}
			add(diagnostic{File: m[1], Line: atoi(m[2]), Col: atoi(m[3]), Severity: sev, Message: m[5], Source: "gcc"})
			continue
		}
		if m := reGo.FindStringSubmatch(t); m != nil {
			src, code := "go", ""
			switch {
			case strings.HasPrefix(t, "vet: "), strings.HasPrefix(t, "vet.exe: "):
				src = "go vet"
			case goTest != "" && (strings.HasPrefix(l, "    ") || strings.HasPrefix(l, "\t")):
				src, code = "go test", goTest // assertion inside a failing test
			}
			add(diagnostic{File: m[1], Line: atoi(m[2]), Col: atoi(m[3]), Severity: "error", Code: code, Message: m[4], Source: src})
			continue
		}
		if m := reGoPanic.FindStringSubmatch(t); m != nil {
			add(diagnostic{Severity: "error", Code: "panic", Message: "panic: " + m[1], Source: "go"})
			continue
		}
		if reESLintFile.MatchString(t) && !strings.Contains(t, " ") {
			eslintFile = t
			continue
		}
		if eslintFile != "" {
			if m := reESLintRow.FindStringSubmatch(l); m != nil {
				add(diagnostic{File: eslintFile, Line: atoi(m[1]), Col: atoi(m[2]), Severity: m[3], Message: m[4], Code: m[5], Source: "eslint"})
				continue
			}
		}
		if m := reGeneric.FindStringSubmatch(t); m != nil && looksLikeSourcePath(m[1]) {
			sev := m[4]
			if sev == "" {
				sev = "error"
			}
			add(diagnostic{File: m[1], Line: atoi(m[2]), Col: atoi(m[3]), Severity: sev, Message: m[5], Source: "generic"})
		}
	}
	return dedupeAndSort(diags)
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

var sourceExts = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".jsx": true, ".vue": true, ".mjs": true, ".cjs": true,
	".py": true, ".rs": true, ".java": true, ".kt": true, ".cs": true, ".c": true, ".h": true, ".cpp": true,
	".cc": true, ".hpp": true, ".php": true, ".rb": true, ".swift": true, ".scala": true, ".css": true, ".scss": true,
	".json": true, ".yaml": true, ".yml": true, ".toml": true, ".xml": true, ".proto": true, ".sql": true,
}

func looksLikeSourcePath(p string) bool {
	return sourceExts[strings.ToLower(filepath.Ext(p))] && !strings.HasPrefix(p, "http")
}

// cleanPath makes paths relative to cwd when they are inside it.
func cleanPath(p, cwd string) string {
	if p == "" {
		return ""
	}
	p = strings.Trim(p, `"' `)
	if filepath.IsAbs(p) && cwd != "" {
		if rel, err := filepath.Rel(cwd, p); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return strings.TrimPrefix(filepath.ToSlash(p), "./")
}

func dedupeAndSort(ds []diagnostic) []diagnostic {
	seen := map[string]bool{}
	out := ds[:0]
	for _, d := range ds {
		key := d.File + "\x00" + strconv.Itoa(d.Line) + "\x00" + strconv.Itoa(d.Col) + "\x00" + d.Message
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, d)
	}
	rank := map[string]int{"error": 0, "warning": 1, "note": 2}
	sort.SliceStable(out, func(i, j int) bool { return rank[out[i].Severity] < rank[out[j].Severity] })
	return out
}
