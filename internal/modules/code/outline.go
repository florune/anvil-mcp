package code

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/syntax"
	"github.com/florune/anvil-mcp/internal/textenc"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxOutlineDirFiles = 30
	maxStructFields    = 25
	maxValueSpecNames  = 30
	maxSignatureChars  = 200
)

type codeOutlineInput struct {
	Path         string `json:"path" jsonschema:"File or directory path inside allowed roots to outline"`
	ExportedOnly bool   `json:"exported_only,omitempty" jsonschema:"If true, include only exported/public declarations (default false)"`
}

type outlineDecl struct {
	Kind       string        `json:"kind"`
	Name       string        `json:"name,omitempty"`
	Names      []string      `json:"names,omitempty"`
	Receiver   string        `json:"receiver,omitempty"`
	TypeParams string        `json:"type_params,omitempty"`
	Signature  string        `json:"signature,omitempty"`
	Fields     []string      `json:"fields,omitempty"`
	Methods    []string      `json:"methods,omitempty"`
	Doc        string        `json:"doc,omitempty"`
	StartLine  int           `json:"start_line"`
	EndLine    int           `json:"end_line,omitempty"`
	Children   []outlineDecl `json:"children,omitempty"`
}

type fileOutline struct {
	File         string `json:"file"`
	Language     string `json:"language"`
	Package      string `json:"package,omitempty"`
	Lines        int    `json:"lines"`
	ParseWarning string `json:"parse_warning,omitempty"`
	// Precision is "syntax" (real parser, exact ranges) or "heuristic"
	// (line patterns; may miss multi-line declarations, no end lines).
	Precision    string        `json:"precision"`
	Declarations []outlineDecl `json:"declarations"`
}

type dirOutlineOutput struct {
	Directory  string        `json:"directory"`
	TotalFiles int           `json:"total_files"`
	Truncated  bool          `json:"truncated,omitempty"`
	Files      []fileOutline `json:"files"`
}

func (m *Module) registerCodeOutline(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "code_outline",
		Description: "Call this FIRST before reading code files >200 lines to inspect types, structs, interfaces, functions, " +
			"methods, and exact line ranges while saving tokens. Uses Go AST for .go files (exact start..end lines, fields, generics) " +
			"and fast structural extraction for TS/JS/Vue/Python/Rust/Java/C#/C/C++. Accepts a single file or a directory (non-recursive).",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Code Outline",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleCodeOutline)
}

func (m *Module) handleCodeOutline(ctx context.Context, _ *mcp.CallToolRequest, in codeOutlineInput) (*mcp.CallToolResult, any, error) {
	resolved, err := m.guard.ResolveExisting(in.Path)
	if err != nil {
		return mcpkit.Error("invalid path: %v", err), nil, nil
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return mcpkit.Error("stat path: %v", err), nil, nil
	}

	if !info.IsDir() {
		outline, err := m.outlineFile(resolved, filepath.Base(resolved), in.ExportedOnly)
		if err != nil {
			return mcpkit.Error("outline %q: %v", in.Path, err), nil, nil
		}
		return mcpkit.JSON(outline, m.security.MaxOutputBytes), nil, nil
	}

	entries, err := os.ReadDir(resolved)
	if err != nil {
		return mcpkit.Error("read directory %q: %v", in.Path, err), nil, nil
	}

	var candidates []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if !isOutlineSupportedExt(ext) {
			continue
		}
		full := filepath.Join(resolved, entry.Name())
		// Verify symlinks stay inside allowed roots.
		safePath, symErr := m.guard.ResolveExisting(full)
		if symErr != nil {
			continue
		}
		st, stErr := os.Stat(safePath)
		if stErr != nil || st.IsDir() {
			continue
		}
		candidates = append(candidates, safePath)
	}
	sort.Strings(candidates)

	total := len(candidates)
	truncated := false
	if len(candidates) > maxOutlineDirFiles {
		candidates = candidates[:maxOutlineDirFiles]
		truncated = true
	}

	outlines := make([]fileOutline, 0, len(candidates))
	for _, filePath := range candidates {
		if err := ctx.Err(); err != nil {
			return mcpkit.Error("outline canceled: %v", err), nil, nil
		}
		outline, err := m.outlineFile(filePath, filepath.Base(filePath), in.ExportedOnly)
		if err != nil {
			// Skip oversized or unreadable files in directory batch with a warning entry.
			outlines = append(outlines, fileOutline{
				File:         filepath.Base(filePath),
				Language:     languageForExt(filepath.Ext(filePath)),
				ParseWarning: err.Error(),
				Declarations: []outlineDecl{},
			})
			continue
		}
		outlines = append(outlines, outline)
	}

	out := dirOutlineOutput{
		Directory:  resolved,
		TotalFiles: total,
		Truncated:  truncated,
		Files:      outlines,
	}
	return mcpkit.JSON(out, m.security.MaxOutputBytes), nil, nil
}

func isOutlineSupportedExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".go", ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs",
		".vue", ".py", ".rs", ".java", ".cs", ".c", ".h", ".cpp", ".cc", ".cxx", ".hpp":
		return true
	default:
		return false
	}
}

func languageForExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".go":
		return "go"
	case ".ts", ".tsx", ".mts", ".cts":
		return "typescript"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "javascript"
	case ".vue":
		return "vue"
	case ".py":
		return "python"
	case ".rs":
		return "rust"
	case ".java":
		return "java"
	case ".cs":
		return "csharp"
	case ".c", ".h":
		return "c"
	case ".cpp", ".cc", ".cxx", ".hpp":
		return "cpp"
	default:
		return strings.TrimPrefix(strings.ToLower(ext), ".")
	}
}

func (m *Module) outlineFile(absPath, displayName string, exportedOnly bool) (fileOutline, error) {
	data, err := m.readFileLimited(absPath)
	if err != nil {
		return fileOutline{}, err
	}
	if isBinaryContent(data) {
		return fileOutline{}, fmt.Errorf("file appears to be binary")
	}

	ext := strings.ToLower(filepath.Ext(absPath))
	lineCount := countLines(data)

	if ext == ".go" {
		return outlineGoFile(absPath, displayName, data, lineCount, exportedOnly)
	}
	if !isOutlineSupportedExt(ext) {
		return fileOutline{}, fmt.Errorf("unsupported file extension %q for code_outline", ext)
	}

	if lang := syntax.LangForExt(ext); lang != "" && syntax.Available(lang) {
		text, _, derr := textenc.Decode(data)
		if derr == nil {
			if decls, err := syntax.Outline(lang, []byte(text)); err == nil {
				return fileOutline{
					File:         displayName,
					Language:     languageForExt(ext),
					Lines:        lineCount,
					Precision:    "syntax",
					Declarations: convertSyntaxDecls(decls, exportedOnly),
				}, nil
			}
		}
	}
	return outlineNonGoFile(displayName, ext, string(data), lineCount, exportedOnly), nil
}

// convertSyntaxDecls maps syntax.Decl trees onto the tool's output shape.
func convertSyntaxDecls(ds []syntax.Decl, exportedOnly bool) []outlineDecl {
	out := []outlineDecl{}
	for _, d := range ds {
		if exportedOnly && !d.Exported {
			continue
		}
		od := outlineDecl{Kind: d.Kind, Name: d.Name, Signature: d.Signature, Doc: d.Doc, StartLine: d.StartLine, EndLine: d.EndLine}
		if len(d.Children) > 0 {
			od.Children = convertSyntaxDecls(d.Children, exportedOnly)
			if len(od.Children) == 0 {
				od.Children = nil
			}
		}
		out = append(out, od)
	}
	return out
}

func countLines(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	n := bytes.Count(data, []byte{'\n'})
	if data[len(data)-1] != '\n' {
		n++
	}
	return n
}

// --- Go AST Outline ---

func outlineGoFile(absPath, displayName string, src []byte, lineCount int, exportedOnly bool) (fileOutline, error) {
	fset := token.NewFileSet()
	file, parseErr := parser.ParseFile(fset, absPath, src, 0)
	if file == nil {
		return fileOutline{}, fmt.Errorf("parse Go file: %w", parseErr)
	}

	out := fileOutline{
		File:         displayName,
		Language:     "go",
		Package:      file.Name.Name,
		Lines:        lineCount,
		Precision:    "syntax",
		Declarations: []outlineDecl{},
	}
	if parseErr != nil {
		out.ParseWarning = parseErr.Error()
	}

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			switch d.Tok {
			case token.TYPE:
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					if exportedOnly && !ast.IsExported(ts.Name.Name) {
						continue
					}
					out.Declarations = append(out.Declarations, extractGoTypeSpec(fset, ts))
				}
			case token.CONST, token.VAR:
				if vd, ok := extractGoValueDecl(fset, d, exportedOnly); ok {
					out.Declarations = append(out.Declarations, vd)
				}
			}
		case *ast.FuncDecl:
			if exportedOnly && !ast.IsExported(d.Name.Name) {
				continue
			}
			out.Declarations = append(out.Declarations, extractGoFuncDecl(fset, d))
		}
	}

	return out, nil
}

func extractGoTypeSpec(fset *token.FileSet, ts *ast.TypeSpec) outlineDecl {
	startLine := fset.Position(ts.Pos()).Line
	endLine := fset.Position(ts.End()).Line
	typeParams := formatGoTypeParams(fset, ts.TypeParams)

	switch t := ts.Type.(type) {
	case *ast.StructType:
		fields := extractGoStructFields(fset, t)
		return outlineDecl{
			Kind:       "struct",
			Name:       ts.Name.Name,
			TypeParams: typeParams,
			Fields:     fields,
			StartLine:  startLine,
			EndLine:    endLine,
		}
	case *ast.InterfaceType:
		methods := extractGoInterfaceMembers(fset, t)
		return outlineDecl{
			Kind:       "interface",
			Name:       ts.Name.Name,
			TypeParams: typeParams,
			Methods:    methods,
			StartLine:  startLine,
			EndLine:    endLine,
		}
	default:
		sig := formatGoNode(fset, ts.Type)
		if ts.Assign.IsValid() {
			sig = "= " + sig
		}
		return outlineDecl{
			Kind:       "type",
			Name:       ts.Name.Name,
			TypeParams: typeParams,
			Signature:  truncateSig(sig),
			StartLine:  startLine,
			EndLine:    endLine,
		}
	}
}

func extractGoStructFields(fset *token.FileSet, st *ast.StructType) []string {
	if st.Fields == nil || len(st.Fields.List) == 0 {
		return nil
	}
	var all []string
	for _, f := range st.Fields.List {
		typeStr := truncateSig(formatGoNode(fset, f.Type))
		if len(f.Names) == 0 {
			// Embedded field.
			all = append(all, typeStr)
			continue
		}
		for _, name := range f.Names {
			all = append(all, name.Name+" "+typeStr)
		}
	}
	if len(all) > maxStructFields {
		extra := len(all) - maxStructFields
		all = append(all[:maxStructFields], fmt.Sprintf("... (+%d more)", extra))
	}
	return all
}

func extractGoInterfaceMembers(fset *token.FileSet, it *ast.InterfaceType) []string {
	if it.Methods == nil || len(it.Methods.List) == 0 {
		return nil
	}
	var members []string
	for _, m := range it.Methods.List {
		if len(m.Names) == 0 {
			// Embedded interface or type constraint.
			members = append(members, truncateSig(formatGoNode(fset, m.Type)))
			continue
		}
		for _, name := range m.Names {
			if ft, ok := m.Type.(*ast.FuncType); ok {
				members = append(members, name.Name+formatGoFuncSig(fset, ft))
			} else {
				members = append(members, name.Name+" "+truncateSig(formatGoNode(fset, m.Type)))
			}
		}
	}
	return members
}

func extractGoFuncDecl(fset *token.FileSet, fn *ast.FuncDecl) outlineDecl {
	kind := "func"
	var recv string
	if fn.Recv != nil && len(fn.Recv.List) > 0 {
		kind = "method"
		recv = "(" + formatGoFieldListItems(fset, fn.Recv) + ")"
	}
	return outlineDecl{
		Kind:       kind,
		Name:       fn.Name.Name,
		Receiver:   recv,
		TypeParams: formatGoTypeParams(fset, fn.Type.TypeParams),
		Signature:  truncateSig(formatGoFuncSig(fset, fn.Type)),
		StartLine:  fset.Position(fn.Pos()).Line,
		EndLine:    fset.Position(fn.End()).Line,
	}
}

func extractGoValueDecl(fset *token.FileSet, gd *ast.GenDecl, exportedOnly bool) (outlineDecl, bool) {
	var names []string
	for _, spec := range gd.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for _, id := range vs.Names {
			if id.Name == "_" {
				continue
			}
			if exportedOnly && !ast.IsExported(id.Name) {
				continue
			}
			names = append(names, id.Name)
		}
	}
	if len(names) == 0 {
		return outlineDecl{}, false
	}
	if len(names) > maxValueSpecNames {
		extra := len(names) - maxValueSpecNames
		names = append(names[:maxValueSpecNames], fmt.Sprintf("... (+%d more)", extra))
	}
	kind := "var"
	if gd.Tok == token.CONST {
		kind = "const"
	}
	return outlineDecl{
		Kind:      kind,
		Names:     names,
		StartLine: fset.Position(gd.Pos()).Line,
		EndLine:   fset.Position(gd.End()).Line,
	}, true
}

func formatGoTypeParams(fset *token.FileSet, fl *ast.FieldList) string {
	if fl == nil || len(fl.List) == 0 {
		return ""
	}
	return "[" + formatGoFieldListItems(fset, fl) + "]"
}

func formatGoFuncSig(fset *token.FileSet, ft *ast.FuncType) string {
	params := "(" + formatGoFieldListItems(fset, ft.Params) + ")"
	if ft.Results == nil || len(ft.Results.List) == 0 {
		return params
	}
	resItems := formatGoFieldListItems(fset, ft.Results)
	if len(ft.Results.List) == 1 && len(ft.Results.List[0].Names) == 0 {
		return params + " " + resItems
	}
	return params + " (" + resItems + ")"
}

func formatGoFieldListItems(fset *token.FileSet, fl *ast.FieldList) string {
	if fl == nil || len(fl.List) == 0 {
		return ""
	}
	parts := make([]string, 0, len(fl.List))
	for _, f := range fl.List {
		typeStr := formatGoNode(fset, f.Type)
		if len(f.Names) == 0 {
			parts = append(parts, typeStr)
			continue
		}
		names := make([]string, 0, len(f.Names))
		for _, n := range f.Names {
			names = append(names, n.Name)
		}
		parts = append(parts, strings.Join(names, ", ")+" "+typeStr)
	}
	return strings.Join(parts, ", ")
}

func formatGoNode(fset *token.FileSet, node any) string {
	var buf bytes.Buffer
	if err := printer.Fprint(&buf, fset, node); err != nil {
		return ""
	}
	return strings.Join(strings.Fields(buf.String()), " ")
}

func truncateSig(s string) string {
	return mcpkit.TruncateEllipsis(s, maxSignatureChars)
}

// --- Non-Go Line-Based Outlines ---

type numberedLine struct {
	num  int
	text string
}

var (
	// TS / JS
	reTSClass     = regexp.MustCompile(`^\s*(export\s+)?(?:default\s+)?(?:abstract\s+)?class\s+([A-Za-z_$][\w$]*)`)
	reTSInterface = regexp.MustCompile(`^\s*(export\s+)?interface\s+([A-Za-z_$][\w$]*)`)
	reTSType      = regexp.MustCompile(`^\s*(export\s+)?type\s+([A-Za-z_$][\w$]*)\s*(?:<[^>]*>)?\s*=`)
	reTSEnum      = regexp.MustCompile(`^\s*(export\s+)?(?:const\s+)?enum\s+([A-Za-z_$][\w$]*)`)
	reTSFunc      = regexp.MustCompile(`^\s*(export\s+)?(?:default\s+)?(?:async\s+)?function\s*\*?\s*([A-Za-z_$][\w$]*)\s*(?:<[^>]*>)?\s*\(`)
	reTSArrowFunc = regexp.MustCompile(`^\s*(export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=\s*(?:async\s+)?(?:\([^)]*\)|[A-Za-z_$][\w$]*)\s*(?::[^=]+)?=>`)
	reTSFuncExpr  = regexp.MustCompile(`^\s*(export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=\s*(?:async\s+)?function\b`)
	reTSExportVal = regexp.MustCompile(`^\s*export\s+(const|let|var)\s+([A-Za-z_$][\w$]*)`)
	reTSMethod    = regexp.MustCompile(`^\s+(?:(?:public|private|protected|static|readonly|override|abstract|async|get|set)\s+)*([A-Za-z_$][\w$]*)\s*(?:<[^>]*>)?\s*\([^)]*\)\s*(?::\s*[^{;]+)?\{`)

	// Python
	rePyClass = regexp.MustCompile(`^(\s*)class\s+([A-Za-z_]\w*)\s*(?:\(([^)]*)\))?\s*:`)
	rePyDef   = regexp.MustCompile(`^(\s*)(?:async\s+)?def\s+([A-Za-z_]\w*)\s*\(([^)]*)\)(?:\s*->\s*([^:]+))?\s*:`)

	// Rust
	reRsFn     = regexp.MustCompile(`^\s*(pub(?:\([^)]*\))?\s+)?(?:(?:async|unsafe|const|extern(?:\s+"[^"]*")?)\s+)*fn\s+([A-Za-z_]\w*)`)
	reRsStruct = regexp.MustCompile(`^\s*(pub(?:\([^)]*\))?\s+)?struct\s+([A-Za-z_]\w*)`)
	reRsEnum   = regexp.MustCompile(`^\s*(pub(?:\([^)]*\))?\s+)?enum\s+([A-Za-z_]\w*)`)
	reRsTrait  = regexp.MustCompile(`^\s*(pub(?:\([^)]*\))?\s+)?(?:unsafe\s+)?trait\s+([A-Za-z_]\w*)`)
	reRsType   = regexp.MustCompile(`^\s*(pub(?:\([^)]*\))?\s+)?type\s+([A-Za-z_]\w*)`)
	reRsImpl   = regexp.MustCompile(`^\s*(?:unsafe\s+)?impl(?:<[^>]*>)?\s+([^{;]+)`)
	reRsMod    = regexp.MustCompile(`^\s*(pub(?:\([^)]*\))?\s+)?mod\s+([A-Za-z_]\w*)`)

	// Java / C#
	reJVMType   = regexp.MustCompile(`^\s*(?:(public|protected|private|internal)\s+)?(?:(?:static|final|abstract|sealed|partial|readonly)\s+)*(class|interface|enum|record|struct)\s+([A-Za-z_]\w*)`)
	reJVMMethod = regexp.MustCompile(`^\s+(?:(public|protected|private|internal)\s+)?(?:(?:static|final|abstract|virtual|override|async|synchronized|extern|new)\s+)*(?:<[^>]+>\s+)?(?:[A-Za-z_][\w.<>,?\[\]\s]*?\s+)([A-Za-z_]\w*)\s*(?:<[^>]+>)?\s*\([^)]*\)\s*(?:throws\s+[^{;]+)?(?:where\s+[^{;]+)?(?:\{|=>)`)

	// C / C++
	reCppType = regexp.MustCompile(`^\s*(?:template\s*<[^>]*>\s*)?(class|struct|enum(?:\s+class)?|namespace)\s+([A-Za-z_]\w*)`)
	reCppFunc = regexp.MustCompile(`^(?:(?:inline|static|extern|virtual|constexpr|consteval|explicit|unsigned|signed|const|struct|class|typename)\s+)*(?:[A-Za-z_][\w:~<>,*&\[\]\s]*?\s+)([A-Za-z_~][\w:~]*)\s*\([^;]*\)\s*(?:const\s*)?(?:noexcept\s*)?(?:override\s*)?(?:final\s*)?\{`)
)

var controlFlowKeywords = map[string]struct{}{
	"if": {}, "else": {}, "for": {}, "while": {}, "do": {}, "switch": {},
	"case": {}, "catch": {}, "try": {}, "finally": {}, "return": {},
	"throw": {}, "new": {}, "delete": {}, "typeof": {}, "await": {},
	"with": {}, "using": {}, "lock": {}, "foreach": {}, "synchronized": {},
	"sizeof": {}, "super": {}, "this": {},
}

func outlineNonGoFile(displayName, ext, content string, lineCount int, exportedOnly bool) fileOutline {
	rawLines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	lines := make([]numberedLine, 0, len(rawLines))
	for i, l := range rawLines {
		lines = append(lines, numberedLine{num: i + 1, text: l})
	}

	var decls []outlineDecl
	switch ext {
	case ".vue":
		scriptLines := extractVueScriptLines(lines)
		decls = outlineTSJS(scriptLines, exportedOnly)
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
		decls = outlineTSJS(lines, exportedOnly)
	case ".py":
		decls = outlinePython(lines, exportedOnly)
	case ".rs":
		decls = outlineRust(lines, exportedOnly)
	case ".java", ".cs":
		decls = outlineJavaCSharp(lines, exportedOnly)
	case ".c", ".h", ".cpp", ".cc", ".cxx", ".hpp":
		decls = outlineCpp(lines)
	}
	if decls == nil {
		decls = []outlineDecl{}
	}

	return fileOutline{
		File:         displayName,
		Language:     languageForExt(ext),
		Lines:        lineCount,
		Precision:    "heuristic",
		Declarations: decls,
	}
}

func extractVueScriptLines(lines []numberedLine) []numberedLine {
	var out []numberedLine
	inScript := false
	for _, l := range lines {
		lower := strings.ToLower(l.text)
		if !inScript {
			if idx := strings.Index(lower, "<script"); idx >= 0 {
				rest := l.text[idx:]
				gt := strings.IndexByte(rest, '>')
				if gt >= 0 {
					afterOpen := rest[gt+1:]
					if endIdx := strings.Index(strings.ToLower(afterOpen), "</script>"); endIdx >= 0 {
						out = append(out, numberedLine{num: l.num, text: afterOpen[:endIdx]})
					} else {
						inScript = true
						if strings.TrimSpace(afterOpen) != "" {
							out = append(out, numberedLine{num: l.num, text: afterOpen})
						}
					}
				} else {
					inScript = true
				}
			}
			continue
		}
		if endIdx := strings.Index(lower, "</script>"); endIdx >= 0 {
			beforeClose := l.text[:endIdx]
			if strings.TrimSpace(beforeClose) != "" {
				out = append(out, numberedLine{num: l.num, text: beforeClose})
			}
			inScript = false
			continue
		}
		out = append(out, l)
	}
	return out
}

func outlineTSJS(lines []numberedLine, exportedOnly bool) []outlineDecl {
	var decls []outlineDecl
	inBlockComment := false

	for _, l := range lines {
		trimmed := strings.TrimSpace(l.text)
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
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
			continue
		}

		add := func(kind, name string, exported bool) {
			if exportedOnly && !exported {
				return
			}
			decls = append(decls, outlineDecl{
				Kind:      kind,
				Name:      name,
				Signature: truncateSig(trimmed),
				StartLine: l.num,
			})
		}

		switch {
		case reTSClass.MatchString(l.text):
			m := reTSClass.FindStringSubmatch(l.text)
			add("class", m[2], m[1] != "")
		case reTSInterface.MatchString(l.text):
			m := reTSInterface.FindStringSubmatch(l.text)
			add("interface", m[2], m[1] != "")
		case reTSType.MatchString(l.text):
			m := reTSType.FindStringSubmatch(l.text)
			add("type", m[2], m[1] != "")
		case reTSEnum.MatchString(l.text):
			m := reTSEnum.FindStringSubmatch(l.text)
			add("enum", m[2], m[1] != "")
		case reTSFunc.MatchString(l.text):
			m := reTSFunc.FindStringSubmatch(l.text)
			add("func", m[2], m[1] != "")
		case reTSArrowFunc.MatchString(l.text):
			m := reTSArrowFunc.FindStringSubmatch(l.text)
			add("func", m[2], m[1] != "")
		case reTSFuncExpr.MatchString(l.text):
			m := reTSFuncExpr.FindStringSubmatch(l.text)
			add("func", m[2], m[1] != "")
		case reTSExportVal.MatchString(l.text):
			m := reTSExportVal.FindStringSubmatch(l.text)
			add(m[1], m[2], true)
		case reTSMethod.MatchString(l.text):
			m := reTSMethod.FindStringSubmatch(l.text)
			if _, isKW := controlFlowKeywords[m[1]]; !isKW {
				exported := !strings.HasPrefix(trimmed, "private ") && !strings.HasPrefix(trimmed, "protected ")
				add("method", m[1], exported)
			}
		}
	}
	return decls
}

func outlinePython(lines []numberedLine, exportedOnly bool) []outlineDecl {
	var decls []outlineDecl
	for _, l := range lines {
		trimmed := strings.TrimSpace(l.text)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if m := rePyClass.FindStringSubmatch(l.text); m != nil {
			name := m[2]
			if exportedOnly && strings.HasPrefix(name, "_") {
				continue
			}
			decls = append(decls, outlineDecl{
				Kind:      "class",
				Name:      name,
				Signature: truncateSig(trimmed),
				StartLine: l.num,
			})
			continue
		}
		if m := rePyDef.FindStringSubmatch(l.text); m != nil {
			indent := m[1]
			name := m[2]
			if exportedOnly && strings.HasPrefix(name, "_") {
				continue
			}
			kind := "func"
			if len(indent) > 0 {
				kind = "method"
			}
			decls = append(decls, outlineDecl{
				Kind:      kind,
				Name:      name,
				Signature: truncateSig(trimmed),
				StartLine: l.num,
			})
		}
	}
	return decls
}

func outlineRust(lines []numberedLine, exportedOnly bool) []outlineDecl {
	var decls []outlineDecl
	inBlockComment := false

	for _, l := range lines {
		trimmed := strings.TrimSpace(l.text)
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
		if strings.HasPrefix(trimmed, "//") {
			continue
		}

		add := func(kind, name string, isPub bool) {
			if exportedOnly && !isPub {
				return
			}
			decls = append(decls, outlineDecl{
				Kind:      kind,
				Name:      strings.TrimSpace(name),
				Signature: truncateSig(trimmed),
				StartLine: l.num,
			})
		}

		switch {
		case reRsFn.MatchString(l.text):
			m := reRsFn.FindStringSubmatch(l.text)
			add("func", m[2], m[1] != "")
		case reRsStruct.MatchString(l.text):
			m := reRsStruct.FindStringSubmatch(l.text)
			add("struct", m[2], m[1] != "")
		case reRsEnum.MatchString(l.text):
			m := reRsEnum.FindStringSubmatch(l.text)
			add("enum", m[2], m[1] != "")
		case reRsTrait.MatchString(l.text):
			m := reRsTrait.FindStringSubmatch(l.text)
			add("trait", m[2], m[1] != "")
		case reRsType.MatchString(l.text):
			m := reRsType.FindStringSubmatch(l.text)
			add("type", m[2], m[1] != "")
		case reRsMod.MatchString(l.text):
			m := reRsMod.FindStringSubmatch(l.text)
			add("mod", m[2], m[1] != "")
		case reRsImpl.MatchString(l.text):
			m := reRsImpl.FindStringSubmatch(l.text)
			if !exportedOnly {
				add("impl", m[1], true)
			}
		}
	}
	return decls
}

func outlineJavaCSharp(lines []numberedLine, exportedOnly bool) []outlineDecl {
	var decls []outlineDecl
	inBlockComment := false

	for _, l := range lines {
		trimmed := strings.TrimSpace(l.text)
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
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
			continue
		}

		if m := reJVMType.FindStringSubmatch(l.text); m != nil {
			vis := m[1]
			if exportedOnly && vis != "public" && vis != "protected" {
				continue
			}
			decls = append(decls, outlineDecl{
				Kind:      m[2],
				Name:      m[3],
				Signature: truncateSig(trimmed),
				StartLine: l.num,
			})
			continue
		}
		if m := reJVMMethod.FindStringSubmatch(l.text); m != nil {
			vis := m[1]
			name := m[2]
			if _, isKW := controlFlowKeywords[name]; isKW {
				continue
			}
			if exportedOnly && vis != "public" && vis != "protected" {
				continue
			}
			decls = append(decls, outlineDecl{
				Kind:      "method",
				Name:      name,
				Signature: truncateSig(trimmed),
				StartLine: l.num,
			})
		}
	}
	return decls
}

func outlineCpp(lines []numberedLine) []outlineDecl {
	var decls []outlineDecl
	inBlockComment := false

	for _, l := range lines {
		trimmed := strings.TrimSpace(l.text)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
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
		if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "*") {
			continue
		}

		if m := reCppType.FindStringSubmatch(l.text); m != nil {
			decls = append(decls, outlineDecl{
				Kind:      strings.Fields(m[1])[0],
				Name:      m[2],
				Signature: truncateSig(trimmed),
				StartLine: l.num,
			})
			continue
		}
		if m := reCppFunc.FindStringSubmatch(l.text); m != nil {
			name := m[1]
			if _, isKW := controlFlowKeywords[name]; isKW {
				continue
			}
			decls = append(decls, outlineDecl{
				Kind:      "func",
				Name:      name,
				Signature: truncateSig(trimmed),
				StartLine: l.num,
			})
		}
	}
	return decls
}
