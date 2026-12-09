package code

import (
	"bufio"
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/textenc"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxDepsScanFiles = 8000

type codeDepsInput struct {
	Path       string `json:"path" jsonschema:"Source file to analyze"`
	Direction  string `json:"direction,omitempty" jsonschema:"imports (what this file uses), importers (who uses this file) or both (default)"`
	MaxResults int    `json:"max_results,omitempty" jsonschema:"Maximum importers listed (default 100, max 500)"`
}

type depImport struct {
	Spec     string `json:"spec"`
	Line     int    `json:"line"`
	Resolved string `json:"resolved,omitempty" jsonschema:"Project file/dir it resolves to (relative to project_root)"`
	External bool   `json:"external,omitempty"`
}

type depImporter struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Spec string `json:"spec"`
}

type codeDepsOutput struct {
	File        string        `json:"file"`
	Language    string        `json:"language"`
	ProjectRoot string        `json:"project_root"`
	Imports     []depImport   `json:"imports,omitempty"`
	Importers   []depImporter `json:"importers,omitempty"`
	Approximate bool          `json:"approximate,omitempty" jsonschema:"Importers matched by namespace/package rather than by file path"`
	Truncated   bool          `json:"truncated,omitempty"`
	Hints       []string      `json:"hints,omitempty"`
}

func (m *Module) registerCodeDeps(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "code_deps",
		Description: "Impact analysis before changing a file: lists what it imports (resolved to project files where possible, external packages flagged) " +
			"and which project files import it. Supports Go, TS/JS/Vue (relative paths, index files, @/ alias), Python, C/C++ (#include), and C#/Java by " +
			"namespace/package (approximate). Example: {path: \"src/api/user.ts\"} or {path: \"internal/auth/token.go\", direction: \"importers\"}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Code Dependencies",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleCodeDeps)
}

type langFamily string

func familyOf(path string) langFamily {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go":
		return "go"
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".vue", ".mts", ".cts":
		return "js"
	case ".py":
		return "python"
	case ".cs":
		return "csharp"
	case ".java", ".kt":
		return "java"
	case ".c", ".h", ".cpp", ".cc", ".cxx", ".hpp", ".hh":
		return "c"
	case ".rs":
		return "rust"
	case ".php":
		return "php"
	}
	return ""
}

func (m *Module) handleCodeDeps(ctx context.Context, _ *mcp.CallToolRequest, in codeDepsInput) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(in.Path) == "" {
		return mcpkit.ErrorWithHints("path is required"), nil, nil
	}
	target, err := m.guard.ResolveExisting(in.Path)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}
	if st, err := os.Stat(target); err != nil || st.IsDir() {
		return mcpkit.ErrorWithHints("path must be a source file"), nil, nil
	}
	fam := familyOf(target)
	if fam == "" {
		return mcpkit.ErrorWithHints(fmt.Sprintf("unsupported file type %s", filepath.Ext(target)), "supported: Go, TS/JS/Vue, Python, C#, Java, C/C++, Rust, PHP"), nil, nil
	}
	dir := strings.ToLower(strings.TrimSpace(in.Direction))
	if dir == "" {
		dir = "both"
	}
	if dir != "both" && dir != "imports" && dir != "importers" {
		return mcpkit.ErrorWithHints(fmt.Sprintf("invalid direction %q", in.Direction), "use imports, importers or both"), nil, nil
	}
	limit := in.MaxResults
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 500)

	root := m.projectRoot(target)
	r := &depResolver{root: root, goModule: goModulePath(root)}
	rel, _ := filepath.Rel(root, target)
	out := codeDepsOutput{File: filepath.ToSlash(rel), Language: string(fam), ProjectRoot: root}

	text, err := readText(target)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}
	if dir != "importers" {
		out.Imports = []depImport{}
		for _, im := range extractImports(fam, target, text) {
			im.Resolved, im.External = r.resolve(fam, target, im.Spec)
			out.Imports = append(out.Imports, im)
		}
	}
	if dir != "imports" {
		out.Importers = []depImporter{}
		var key string
		switch fam {
		case "csharp", "java":
			key = declaredNamespace(fam, text)
			out.Approximate = true
			if key == "" {
				out.Hints = append(out.Hints, "no namespace/package declaration found, so importers cannot be determined")
			}
		case "rust", "php":
			out.Hints = append(out.Hints, "importer search is not supported for "+string(fam)+"; use code_find_symbol on the items you change")
		}
		if fam != "rust" && fam != "php" && (key != "" || !out.Approximate) {
			scanned := 0
			_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err != nil || ctx.Err() != nil {
					return nil
				}
				if d.IsDir() {
					if p != root && isIgnoredDir(d.Name()) {
						return filepath.SkipDir
					}
					return nil
				}
				if familyOf(p) != fam || samePathFold(p, target) {
					return nil
				}
				if scanned++; scanned > maxDepsScanFiles {
					out.Truncated = true
					return filepath.SkipAll
				}
				src, err := readText(p)
				if err != nil {
					return nil
				}
				prel, _ := filepath.Rel(root, p)
				for _, im := range extractImports(fam, p, src) {
					if r.points(fam, p, im.Spec, target, key) {
						if len(out.Importers) >= limit {
							out.Truncated = true
							return filepath.SkipAll
						}
						out.Importers = append(out.Importers, depImporter{File: filepath.ToSlash(prel), Line: im.Line, Spec: im.Spec})
						break
					}
				}
				return nil
			})
			sort.Slice(out.Importers, func(i, j int) bool { return out.Importers[i].File < out.Importers[j].File })
			if len(out.Importers) == 0 {
				out.Hints = append(out.Hints, "no project file imports this file (it may be an entry point, loaded dynamically, or referenced from another project)")
			}
		}
	}
	return mcpkit.JSON(out, m.security.MaxOutputBytes), nil, nil
}

func readText(p string) (string, error) {
	st, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if st.Size() > 2<<20 {
		return "", fmt.Errorf("%s is too large", filepath.Base(p))
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	t, _, err := textenc.Decode(b)
	return t, err
}

func samePathFold(a, b string) bool { return strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) }

// projectRoot walks up from the file to the nearest project marker, staying
// inside allowed roots; falls back to the workspace base.
func (m *Module) projectRoot(file string) string {
	markers := []string{"go.mod", "package.json", "pyproject.toml", "setup.py", "Cargo.toml", "pom.xml", "build.gradle", "composer.json", ".git"}
	dir := filepath.Dir(file)
	for {
		if _, err := m.guard.ResolveExisting(dir); err != nil {
			break
		}
		for _, mk := range markers {
			if _, err := os.Stat(filepath.Join(dir, mk)); err == nil {
				return dir
			}
		}
		if g, _ := filepath.Glob(filepath.Join(dir, "*.sln")); len(g) > 0 {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return m.guard.Base()
}

func goModulePath(root string) string {
	f, err := os.Open(filepath.Join(root, "go.mod"))
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); strings.HasPrefix(l, "module ") {
			return strings.Trim(strings.TrimSpace(strings.TrimPrefix(l, "module")), `"`)
		}
	}
	return ""
}

var (
	reJSImport   = regexp.MustCompile(`(?m)(?:^|[;\s])(?:import|export)\s+(?:type\s+)?(?:[^'"` + "`" + `;]*?\s+from\s+)?['"]([^'"]+)['"]`)
	reJSRequire  = regexp.MustCompile(`(?:require|import)\s*\(\s*['"]([^'"]+)['"]\s*\)`)
	rePyImport   = regexp.MustCompile(`(?m)^\s*import\s+([A-Za-z_][\w.]*(?:\s*,\s*[A-Za-z_][\w.]*)*)`)
	rePyFrom     = regexp.MustCompile(`(?m)^\s*from\s+(\.*[\w.]*)\s+import\s`)
	reCSUsing    = regexp.MustCompile(`(?m)^\s*(?:global\s+)?using\s+(?:static\s+)?(?:\w+\s*=\s*)?([\w.]+)\s*;`)
	reJavaImport = regexp.MustCompile(`(?m)^\s*import\s+(?:static\s+)?([\w.]+(?:\.\*)?)\s*;?`)
	reRustUse    = regexp.MustCompile(`(?m)^\s*(?:pub\s+)?(?:use\s+([\w:]+)|mod\s+(\w+)\s*;)`)
	reInclude    = regexp.MustCompile(`(?m)^\s*#\s*include\s*([<"])([^>"]+)[>"]`)
	rePHPUse     = regexp.MustCompile(`(?m)^\s*use\s+([\w\\]+)`)
	rePHPReq     = regexp.MustCompile(`(?:require|include)(?:_once)?\s*\(?\s*['"]([^'"]+)['"]`)
	reCSNS       = regexp.MustCompile(`(?m)^\s*namespace\s+([\w.]+)`)
	reJavaPkg    = regexp.MustCompile(`(?m)^\s*package\s+([\w.]+)\s*;?`)
)

func lineOf(text string, offset int) int { return strings.Count(text[:offset], "\n") + 1 }

// extractImports finds import specifiers with their line numbers.
func extractImports(fam langFamily, path, text string) []depImport {
	var out []depImport
	addAll := func(re *regexp.Regexp, group int) {
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			if m[2*group] < 0 {
				continue
			}
			out = append(out, depImport{Spec: text[m[2*group]:m[2*group+1]], Line: lineOf(text, m[2*group])})
		}
	}
	switch fam {
	case "go":
		fset := token.NewFileSet()
		f, _ := parser.ParseFile(fset, path, text, parser.ImportsOnly)
		if f == nil {
			return nil
		}
		for _, im := range f.Imports {
			spec, _ := strconv.Unquote(im.Path.Value)
			out = append(out, depImport{Spec: spec, Line: fset.Position(im.Pos()).Line})
		}
	case "js":
		addAll(reJSImport, 1)
		addAll(reJSRequire, 1)
	case "python":
		for _, m := range rePyImport.FindAllStringSubmatchIndex(text, -1) {
			for _, part := range strings.Split(text[m[2]:m[3]], ",") {
				out = append(out, depImport{Spec: strings.TrimSpace(part), Line: lineOf(text, m[2])})
			}
		}
		addAll(rePyFrom, 1)
	case "csharp":
		addAll(reCSUsing, 1)
	case "java":
		addAll(reJavaImport, 1)
	case "rust":
		for _, m := range reRustUse.FindAllStringSubmatchIndex(text, -1) {
			if m[2] >= 0 {
				out = append(out, depImport{Spec: text[m[2]:m[3]], Line: lineOf(text, m[2])})
			} else if m[4] >= 0 {
				out = append(out, depImport{Spec: "mod " + text[m[4]:m[5]], Line: lineOf(text, m[4])})
			}
		}
	case "c":
		for _, m := range reInclude.FindAllStringSubmatchIndex(text, -1) {
			spec := text[m[4]:m[5]]
			if text[m[2]:m[3]] == "<" {
				spec = "<" + spec + ">"
			}
			out = append(out, depImport{Spec: spec, Line: lineOf(text, m[4])})
		}
	case "php":
		addAll(rePHPUse, 1)
		addAll(rePHPReq, 1)
	}
	// De-duplicate identical specifiers (re-exports, repeated requires).
	seen := map[string]bool{}
	dedup := out[:0]
	for _, im := range out {
		if !seen[im.Spec] {
			seen[im.Spec] = true
			dedup = append(dedup, im)
		}
	}
	sort.SliceStable(dedup, func(i, j int) bool { return dedup[i].Line < dedup[j].Line })
	return dedup
}

func declaredNamespace(fam langFamily, text string) string {
	re := reCSNS
	if fam == "java" {
		re = reJavaPkg
	}
	if m := re.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}

type depResolver struct {
	root     string
	goModule string
}

var jsExts = []string{"", ".ts", ".tsx", ".js", ".jsx", ".vue", ".mjs", ".cjs", ".d.ts", "/index.ts", "/index.tsx", "/index.js", "/index.jsx", "/index.vue"}

// resolve maps a specifier to a project path (relative to root), or reports external.
func (r *depResolver) resolve(fam langFamily, from, spec string) (string, bool) {
	p := r.resolveAbs(fam, from, spec)
	if p == "" {
		return "", isExternal(fam, spec, r.goModule)
	}
	rel, err := filepath.Rel(r.root, p)
	if err != nil {
		return filepath.ToSlash(p), false
	}
	return filepath.ToSlash(rel), false
}

func (r *depResolver) resolveAbs(fam langFamily, from, spec string) string {
	exists := func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && !st.IsDir()
	}
	dirExists := func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && st.IsDir()
	}
	switch fam {
	case "js":
		var base string
		switch {
		case strings.HasPrefix(spec, "./"), strings.HasPrefix(spec, "../"):
			base = filepath.Join(filepath.Dir(from), filepath.FromSlash(spec))
		case strings.HasPrefix(spec, "@/"), strings.HasPrefix(spec, "~/"):
			base = filepath.Join(r.root, "src", filepath.FromSlash(spec[2:]))
		case strings.HasPrefix(spec, "/"):
			base = filepath.Join(r.root, filepath.FromSlash(spec))
		default:
			return ""
		}
		for _, ext := range jsExts {
			if p := base + filepath.FromSlash(ext); exists(p) {
				return p
			}
		}
	case "python":
		dots := len(spec) - len(strings.TrimLeft(spec, "."))
		mod := strings.ReplaceAll(strings.TrimLeft(spec, "."), ".", string(filepath.Separator))
		var bases []string
		if dots > 0 {
			b := filepath.Dir(from)
			for i := 1; i < dots; i++ {
				b = filepath.Dir(b)
			}
			bases = []string{b}
		} else {
			bases = []string{r.root, filepath.Join(r.root, "src"), filepath.Dir(from)}
		}
		for _, b := range bases {
			cand := filepath.Join(b, mod)
			if mod != "" && exists(cand+".py") {
				return cand + ".py"
			}
			if exists(filepath.Join(cand, "__init__.py")) {
				return filepath.Join(cand, "__init__.py")
			}
		}
	case "go":
		if r.goModule != "" && (spec == r.goModule || strings.HasPrefix(spec, r.goModule+"/")) {
			d := filepath.Join(r.root, filepath.FromSlash(strings.TrimPrefix(strings.TrimPrefix(spec, r.goModule), "/")))
			if dirExists(d) {
				return d
			}
		}
	case "c":
		if strings.HasPrefix(spec, "<") {
			return ""
		}
		for _, b := range []string{filepath.Dir(from), r.root, filepath.Join(r.root, "include"), filepath.Join(r.root, "src")} {
			if p := filepath.Join(b, filepath.FromSlash(spec)); exists(p) {
				return p
			}
		}
	case "php":
		if strings.HasSuffix(spec, ".php") {
			if p := filepath.Join(filepath.Dir(from), filepath.FromSlash(spec)); exists(p) {
				return p
			}
		}
	}
	return ""
}

func isExternal(fam langFamily, spec, goModule string) bool {
	switch fam {
	case "js":
		return !strings.HasPrefix(spec, ".") && !strings.HasPrefix(spec, "/") && !strings.HasPrefix(spec, "@/") && !strings.HasPrefix(spec, "~/")
	case "go":
		return goModule == "" || !(spec == goModule || strings.HasPrefix(spec, goModule+"/"))
	case "python":
		return !strings.HasPrefix(spec, ".")
	case "c":
		return strings.HasPrefix(spec, "<")
	}
	return false
}

// points reports whether an import in file `from` refers to target (or, for
// C#/Java, to the target's namespace/package key).
func (r *depResolver) points(fam langFamily, from, spec, target, key string) bool {
	switch fam {
	case "csharp":
		return spec == key
	case "java":
		return strings.HasPrefix(spec, key+".") && !strings.Contains(strings.TrimPrefix(spec, key+"."), ".")
	case "go":
		p := r.resolveAbs(fam, from, spec)
		return p != "" && samePathFold(p, filepath.Dir(target))
	}
	p := r.resolveAbs(fam, from, spec)
	if p == "" {
		return false
	}
	if samePathFold(p, target) {
		return true
	}
	// Python package __init__ re-export or C header with the same name.
	return fam == "python" && samePathFold(filepath.Dir(p), strings.TrimSuffix(target, ".py"))
}
