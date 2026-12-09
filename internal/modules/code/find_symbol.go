package code

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/syntax"
	"github.com/florune/anvil-mcp/internal/textenc"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxSymbolHitsCap = 200
	maxSnippetChars  = 180
)

type codeFindSymbolInput struct {
	Path         string `json:"path,omitempty" jsonschema:"File or directory to search (default: the workspace root)"`
	Symbol       string `json:"symbol" jsonschema:"Exact identifier to find (e.g. NewServer, handleLogin)"`
	Kind         string `json:"kind,omitempty" jsonschema:"all (default), def or ref"`
	IgnoreCase   bool   `json:"ignore_case,omitempty" jsonschema:"Case-insensitive symbol matching (default false)"`
	ExcludeTests bool   `json:"exclude_tests,omitempty" jsonschema:"Skip test files (*_test.go, *.spec.ts, test_*.py, tests/ ...). By default they are included but listed after source files"`
	MaxHits      int    `json:"max_hits,omitempty" jsonschema:"Maximum hits to return (default 100, max 200). Definitions are always returned first"`
}

type symbolHit struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Kind    string `json:"kind"`
	In      string `json:"in,omitempty" jsonschema:"Enclosing function or method (Go)"`
	Test    bool   `json:"test,omitempty"`
	Snippet string `json:"snippet"`
}

type codeFindSymbolOutput struct {
	Root         string      `json:"root"`
	Symbol       string      `json:"symbol"`
	Kind         string      `json:"kind"`
	FilesScanned int         `json:"files_scanned"`
	Defs         int         `json:"defs"`
	Refs         int         `json:"refs"`
	TotalHits    int         `json:"total_hits"`
	Truncated    bool        `json:"truncated"`
	Hits         []symbolHit `json:"hits"`
	Hints        []string    `json:"hints,omitempty"`
}

func (m *Module) registerCodeFindSymbol(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "code_find_symbol",
		Description: "Use instead of grepping for a function/type name. Finds definitions and references of an exact identifier across a directory: " +
			"definitions first, then references in source files, then tests. Go uses the AST (ignores comments/strings, exact def vs ref, " +
			"reports the enclosing function); other languages use whole-word scanning. Example: {symbol: \"handleLogin\", kind: \"def\"}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Find Code Symbol",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleCodeFindSymbol)
}

func (m *Module) handleCodeFindSymbol(ctx context.Context, _ *mcp.CallToolRequest, in codeFindSymbolInput) (*mcp.CallToolResult, any, error) {
	symbol := strings.TrimSpace(in.Symbol)
	if symbol == "" {
		return mcpkit.Error("symbol must not be empty"), nil, nil
	}

	kind := strings.ToLower(strings.TrimSpace(in.Kind))
	if kind == "" {
		kind = "all"
	}
	if kind != "all" && kind != "def" && kind != "ref" {
		return mcpkit.Error("invalid kind %q: must be \"all\", \"def\", or \"ref\"", in.Kind), nil, nil
	}

	maxHits := in.MaxHits
	if maxHits <= 0 {
		maxHits = m.cfg.MaxSymbolHits
	}
	if maxHits <= 0 {
		maxHits = 100
	}
	if maxHits > maxSymbolHitsCap {
		maxHits = maxSymbolHitsCap
	}

	path := in.Path
	if strings.TrimSpace(path) == "" {
		path = m.guard.Base()
	}
	resolved, err := m.guard.ResolveExisting(path)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return mcpkit.Error("stat path: %v", err), nil, nil
	}

	type fileJob struct {
		absPath string
		relPath string
		isGo    bool
	}

	var jobs []fileJob
	if !info.IsDir() {
		jobs = append(jobs, fileJob{
			absPath: resolved,
			relPath: filepath.Base(resolved),
			isGo:    strings.EqualFold(filepath.Ext(resolved), ".go"),
		})
	} else {
		walkErr := filepath.WalkDir(resolved, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if p == resolved {
				return nil
			}

			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				// Verify file symlink stays inside allowed roots.
				safe, symErr := m.guard.ResolveExisting(p)
				if symErr != nil {
					return nil
				}
				st, stErr := os.Stat(safe)
				if stErr != nil || st.IsDir() {
					return nil
				}
				ext := strings.ToLower(filepath.Ext(d.Name()))
				if !isSupportedCodeExt(ext) {
					return nil
				}
				rel, relErr := filepath.Rel(resolved, p)
				if relErr != nil {
					rel = d.Name()
				}
				jobs = append(jobs, fileJob{
					absPath: safe,
					relPath: filepath.ToSlash(rel),
					isGo:    ext == ".go",
				})
				return nil
			}

			if d.IsDir() {
				if isIgnoredDir(d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}

			ext := strings.ToLower(filepath.Ext(d.Name()))
			if !isSupportedCodeExt(ext) {
				return nil
			}
			rel, relErr := filepath.Rel(resolved, p)
			if relErr != nil {
				rel = d.Name()
			}
			jobs = append(jobs, fileJob{
				absPath: p,
				relPath: filepath.ToSlash(rel),
				isGo:    ext == ".go",
			})
			return nil
		})
		if walkErr != nil {
			return mcpkit.Error("walk path %q: %v", in.Path, walkErr), nil, nil
		}
	}

	sort.Slice(jobs, func(i, j int) bool {
		return jobs[i].relPath < jobs[j].relPath
	})

	wordRe, defRe := compileNonGoMatchers(symbol, in.IgnoreCase)

	perFileHits := make([][]symbolHit, len(jobs))
	numWorkers := runtime.NumCPU()
	if numWorkers > 8 {
		numWorkers = 8
	}
	if numWorkers < 1 {
		numWorkers = 1
	}
	if len(jobs) < numWorkers {
		numWorkers = len(jobs)
	}

	if numWorkers > 0 {
		jobCh := make(chan int, len(jobs))
		for i := range jobs {
			jobCh <- i
		}
		close(jobCh)

		var wg sync.WaitGroup
		wg.Add(numWorkers)
		for w := 0; w < numWorkers; w++ {
			go func() {
				defer wg.Done()
				for idx := range jobCh {
					if ctx.Err() != nil {
						return
					}
					job := jobs[idx]
					test := isTestFile(job.relPath)
					if test && in.ExcludeTests {
						continue
					}
					data, readErr := m.readFileLimited(job.absPath)
					if readErr != nil {
						continue
					}
					text, _, decErr := textenc.Decode(data)
					if decErr != nil {
						continue // binary
					}
					var fh []symbolHit
					if job.isGo {
						fh = findGoSymbol(job.absPath, job.relPath, []byte(text), symbol, kind, in.IgnoreCase)
					} else if sh, ok := findSyntaxSymbol(job.relPath, text, symbol, kind, in.IgnoreCase); ok {
						fh = sh
					} else {
						fh = findNonGoSymbol(job.relPath, []byte(text), kind, wordRe, defRe)
					}
					for i := range fh {
						fh[i].Test = test
					}
					perFileHits[idx] = fh
				}
			}()
		}
		wg.Wait()
	}

	if err := ctx.Err(); err != nil {
		return mcpkit.Error("search canceled: %v", err), nil, nil
	}

	// Ranking: definitions (source, then tests), then references (source, then
	// tests); file order and line order are kept within each group. Truncation
	// therefore never drops a definition in favour of a reference.
	var all []symbolHit
	for _, fileHits := range perFileHits {
		all = append(all, fileHits...)
	}
	rank := func(h symbolHit) int {
		r := 0
		if h.Kind != "def" {
			r += 2
		}
		if h.Test {
			r++
		}
		return r
	}
	sort.SliceStable(all, func(i, j int) bool { return rank(all[i]) < rank(all[j]) })

	out := codeFindSymbolOutput{Root: resolved, Symbol: symbol, Kind: kind, FilesScanned: len(jobs), TotalHits: len(all), Hits: []symbolHit{}}
	for _, h := range all {
		if h.Kind == "def" {
			out.Defs++
		} else {
			out.Refs++
		}
		if len(out.Hits) < maxHits {
			out.Hits = append(out.Hits, h)
		} else {
			out.Truncated = true
		}
	}
	switch {
	case len(all) == 0:
		if !in.IgnoreCase {
			out.Hints = append(out.Hints, "no exact match; retry with ignore_case: true if the casing may differ")
		}
		out.Hints = append(out.Hints, "symbol must be a whole identifier; use fast_search for partial names or text")
	case out.Defs == 0 && kind != "ref":
		out.Hints = append(out.Hints, "only references were found: the definition is outside this path (another directory, a dependency, or generated code)")
	}
	if out.Truncated {
		out.Hints = append(out.Hints, "truncated: definitions are listed first; narrow path or use kind: \"def\"")
	}
	return mcpkit.JSON(out, m.security.MaxOutputBytes), nil, nil
}

func matchSymbol(candidate, target string, ignoreCase bool) bool {
	if ignoreCase {
		return strings.EqualFold(candidate, target)
	}
	return candidate == target
}

func findGoSymbol(absPath, relPath string, src []byte, symbol, wantKind string, ignoreCase bool) []symbolHit {
	fset := token.NewFileSet()
	// Mode 0 excludes comments from the AST; string literals are *ast.BasicLit (never *ast.Ident).
	file, _ := parser.ParseFile(fset, absPath, src, 0)
	if file == nil {
		return nil
	}

	defIdents := collectGoDefIdents(file)
	lines := strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n")

	type lineKindKey struct {
		line int
		kind string
	}
	seen := make(map[lineKindKey]struct{})
	var hits []symbolHit

	for _, decl := range file.Decls {
		enclosing := ""
		var declName *ast.Ident
		if fd, ok := decl.(*ast.FuncDecl); ok {
			enclosing = goFuncLabel(fd)
			declName = fd.Name
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			if !matchSymbol(id.Name, symbol, ignoreCase) {
				return true
			}
			hitKind := "ref"
			if defIdents[id] {
				hitKind = "def"
			}
			if wantKind != "all" && hitKind != wantKind {
				return true
			}
			lineNum := fset.Position(id.Pos()).Line
			if lineNum <= 0 || lineNum > len(lines) {
				return true
			}
			key := lineKindKey{line: lineNum, kind: hitKind}
			if _, exists := seen[key]; exists {
				return true
			}
			seen[key] = struct{}{}
			in := enclosing
			if id == declName {
				in = "" // the function's own name
			}
			hits = append(hits, symbolHit{
				File:    relPath,
				Line:    lineNum,
				Kind:    hitKind,
				In:      in,
				Snippet: trimSnippet(lines[lineNum-1]),
			})
			return true
		})
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Line != hits[j].Line {
			return hits[i].Line < hits[j].Line
		}
		return hits[i].Kind < hits[j].Kind
	})
	return hits
}

func collectGoDefIdents(file *ast.File) map[*ast.Ident]bool {
	defs := make(map[*ast.Ident]bool)
	markFieldNames := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, f := range fl.List {
			for _, id := range f.Names {
				defs[id] = true
			}
		}
	}

	for _, decl := range file.Decls {
		ast.Inspect(decl, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.FuncDecl:
				if node.Name != nil {
					defs[node.Name] = true
				}
				markFieldNames(node.Recv)
				if node.Type != nil {
					markFieldNames(node.Type.TypeParams)
					markFieldNames(node.Type.Params)
					markFieldNames(node.Type.Results)
				}
			case *ast.FuncLit:
				if node.Type != nil {
					markFieldNames(node.Type.Params)
					markFieldNames(node.Type.Results)
				}
			case *ast.TypeSpec:
				if node.Name != nil {
					defs[node.Name] = true
				}
				markFieldNames(node.TypeParams)
			case *ast.ValueSpec:
				for _, id := range node.Names {
					defs[id] = true
				}
			case *ast.StructType:
				markFieldNames(node.Fields)
			case *ast.InterfaceType:
				markFieldNames(node.Methods)
			case *ast.AssignStmt:
				if node.Tok == token.DEFINE {
					for _, lhs := range node.Lhs {
						if id, ok := lhs.(*ast.Ident); ok {
							defs[id] = true
						}
					}
				}
			case *ast.RangeStmt:
				if node.Tok == token.DEFINE {
					if id, ok := node.Key.(*ast.Ident); ok {
						defs[id] = true
					}
					if id, ok := node.Value.(*ast.Ident); ok {
						defs[id] = true
					}
				}
			case *ast.LabeledStmt:
				if node.Label != nil {
					defs[node.Label] = true
				}
			}
			return true
		})
	}
	return defs
}

func compileNonGoMatchers(symbol string, ignoreCase bool) (wordRe, defRe *regexp.Regexp) {
	prefix := ""
	if ignoreCase {
		prefix = "(?i)"
	}
	quoted := regexp.QuoteMeta(symbol)
	wordRe = regexp.MustCompile(prefix + `(?:^|[^A-Za-z0-9_])` + quoted + `(?:$|[^A-Za-z0-9_])`)
	defRe = regexp.MustCompile(prefix +
		`(?:(?:^|\s)(?:(?:export|default|public|private|protected|internal|pub(?:\([^)]*\))?|static|final|abstract|async|unsafe|override|virtual|readonly|inline|extern|const)\s+)*(?:class|interface|type|struct|enum|trait|record|mod|namespace|function\s*\*?|fn|def|func|const|let|var|val)\s+` + quoted + `(?:$|[^A-Za-z0-9_])` +
		`|^\s*(?:(?:public|private|protected|internal|static|final|abstract|async|virtual|override|get|set)\s+)*` + quoted + `\s*(?:<[^>]*>)?\s*\([^)]*\)\s*(?::[^{;]+)?\{)`)
	return wordRe, defRe
}

func findNonGoSymbol(relPath string, data []byte, wantKind string, wordRe, defRe *regexp.Regexp) []symbolHit {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	var hits []symbolHit
	inBlockComment := false

	for i, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			continue
		}
		if inBlockComment {
			if strings.Contains(trimmed, "*/") {
				inBlockComment = false
			}
			continue
		}
		if strings.HasPrefix(trimmed, "/*") {
			if !strings.Contains(trimmed, "*/") {
				inBlockComment = true
			}
			continue
		}
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "*") {
			continue
		}

		// Strip obvious trailing // comments outside simple string quotes to reduce comment noise.
		searchable := stripSimpleLineComment(trimmed)
		if !wordRe.MatchString(searchable) {
			continue
		}

		hitKind := "ref"
		if defRe.MatchString(searchable) {
			hitKind = "def"
		}
		if wantKind != "all" && hitKind != wantKind {
			continue
		}

		hits = append(hits, symbolHit{
			File:    relPath,
			Line:    i + 1,
			Kind:    hitKind,
			Snippet: trimSnippet(trimmed),
		})
	}
	return hits
}

func stripSimpleLineComment(line string) string {
	var inSingle, inDouble, escaped bool
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && (inSingle || inDouble) {
			escaped = true
			continue
		}
		if c == '\'' && !inDouble {
			inSingle = !inSingle
			continue
		}
		if c == '"' && !inSingle {
			inDouble = !inDouble
			continue
		}
		if !inSingle && !inDouble && c == '/' && i+1 < len(line) && line[i+1] == '/' {
			return strings.TrimSpace(line[:i])
		}
	}
	return line
}

func trimSnippet(s string) string {
	return mcpkit.TruncateEllipsis(strings.TrimSpace(s), maxSnippetChars)
}

// goFuncLabel renders "func Name" or "method (*T).Name" for hit context.
func goFuncLabel(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return "func " + fd.Name.Name
	}
	recv := ""
	switch t := fd.Recv.List[0].Type.(type) {
	case *ast.StarExpr:
		if id, ok := t.X.(*ast.Ident); ok {
			recv = "*" + id.Name
		} else if ix, ok := t.X.(*ast.IndexExpr); ok {
			if id, ok := ix.X.(*ast.Ident); ok {
				recv = "*" + id.Name
			}
		}
	case *ast.Ident:
		recv = t.Name
	case *ast.IndexExpr:
		if id, ok := t.X.(*ast.Ident); ok {
			recv = id.Name
		}
	}
	return "method (" + recv + ")." + fd.Name.Name
}

// isTestFile recognizes common test file and directory conventions.
func isTestFile(rel string) bool {
	r := strings.ToLower(rel)
	base := path.Base(r)
	for _, dir := range []string{"test/", "tests/", "__tests__/", "spec/", "testdata/"} {
		if strings.HasPrefix(r, dir) || strings.Contains(r, "/"+dir) {
			return true
		}
	}
	switch {
	case strings.HasSuffix(base, "_test.go"),
		strings.Contains(base, ".test."), strings.Contains(base, ".spec."),
		strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py"),
		strings.HasSuffix(base, "_test.py"),
		strings.HasSuffix(base, "tests.cs"), strings.HasSuffix(base, "test.cs"),
		strings.HasSuffix(base, "test.java"), strings.HasSuffix(base, "tests.java"),
		strings.HasSuffix(base, "_test.rs"):
		return true
	}
	return false
}

// findSyntaxSymbol uses the syntax engine (tree-sitter) when available for the
// file's language: comments and strings are ignored and def/ref is exact.
func findSyntaxSymbol(relPath, text, symbol, wantKind string, ignoreCase bool) ([]symbolHit, bool) {
	lang := syntax.LangForPath(relPath)
	if lang == "" || lang == "go" || !syntax.Available(lang) {
		return nil, false
	}
	hits, err := syntax.FindSymbol(lang, []byte(text), symbol, ignoreCase)
	if err != nil {
		return nil, false
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	out := make([]symbolHit, 0, len(hits))
	for _, h := range hits {
		if wantKind != "all" && h.Kind != wantKind {
			continue
		}
		snippet := ""
		if h.Line >= 1 && h.Line <= len(lines) {
			snippet = trimSnippet(strings.TrimSpace(lines[h.Line-1]))
		}
		out = append(out, symbolHit{File: relPath, Line: h.Line, Kind: h.Kind, In: h.In, Snippet: snippet})
	}
	return out, true
}
