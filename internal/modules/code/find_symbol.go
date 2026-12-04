package code

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/florune/anvil-mcp/internal/mcpkit"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxSymbolHitsCap = 200
	maxSnippetChars  = 180
)

type codeFindSymbolInput struct {
	Path       string `json:"path" jsonschema:"File or directory path inside allowed roots to search"`
	Symbol     string `json:"symbol" jsonschema:"Exact symbol identifier to find"`
	Kind       string `json:"kind,omitempty" jsonschema:"Filter by hit kind: all (default), def, or ref"`
	IgnoreCase bool   `json:"ignore_case,omitempty" jsonschema:"Case-insensitive symbol matching (default false)"`
	MaxHits    int    `json:"max_hits,omitempty" jsonschema:"Maximum hits to return (default from config, max 200)"`
}

type symbolHit struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Kind    string `json:"kind"`
	Snippet string `json:"snippet"`
}

type codeFindSymbolOutput struct {
	Root         string      `json:"root"`
	Symbol       string      `json:"symbol"`
	Kind         string      `json:"kind"`
	FilesScanned int         `json:"files_scanned"`
	TotalHits    int         `json:"total_hits"`
	Truncated    bool        `json:"truncated"`
	Hits         []symbolHit `json:"hits"`
}

func (m *Module) registerCodeFindSymbol(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "code_find_symbol",
		Description: "Find definitions and/or references of an exact symbol across a file or directory. " +
			"Uses Go AST for .go files (completely ignoring comments and string literals, accurately distinguishing def vs ref) " +
			"and concurrent bounded whole-word scanning for other source languages.",
		Annotations: mcpkit.ReadOnlyAnnotations("Find Code Symbol"),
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

	resolved, err := m.guard.ResolveExisting(in.Path)
	if err != nil {
		return mcpkit.Error("invalid path: %v", err), nil, nil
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
					data, readErr := m.readFileLimited(job.absPath)
					if readErr != nil || isBinaryContent(data) {
						continue
					}
					if job.isGo {
						perFileHits[idx] = findGoSymbol(job.absPath, job.relPath, data, symbol, kind, in.IgnoreCase)
					} else {
						perFileHits[idx] = findNonGoSymbol(job.relPath, data, kind, wordRe, defRe)
					}
				}
			}()
		}
		wg.Wait()
	}

	if err := ctx.Err(); err != nil {
		return mcpkit.Error("search canceled: %v", err), nil, nil
	}

	hits := make([]symbolHit, 0, min(maxHits, 64))
	totalHits := 0
	truncated := false
	for _, fileHits := range perFileHits {
		for _, h := range fileHits {
			totalHits++
			if len(hits) < maxHits {
				hits = append(hits, h)
			} else {
				truncated = true
			}
		}
	}

	out := codeFindSymbolOutput{
		Root:         resolved,
		Symbol:       symbol,
		Kind:         kind,
		FilesScanned: len(jobs),
		TotalHits:    totalHits,
		Truncated:    truncated,
		Hits:         hits,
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
			hits = append(hits, symbolHit{
				File:    relPath,
				Line:    lineNum,
				Kind:    hitKind,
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
