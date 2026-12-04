// Package syntax extracts declarations and symbol occurrences from source code
// using real parsers: go/ast for Go and tree-sitter (cgo builds) for C, C++,
// C#, Java, JavaScript, TypeScript/TSX, Python, Rust, PHP and Vue scripts.
// Builds without cgo report Available() == false for tree-sitter languages so
// callers can fall back to heuristics.
package syntax

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// ErrUnsupported means no parser is available for the language in this build.
var ErrUnsupported = errors.New("language not supported by the syntax engine in this build")

// MaxSourceBytes is the largest file the syntax engine parses.
const MaxSourceBytes = 4 << 20

// Decl is one declaration with exact line range (1-based, inclusive).
type Decl struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Receiver  string `json:"receiver,omitempty"`
	Signature string `json:"signature,omitempty"`
	Doc       string `json:"doc,omitempty"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Exported  bool   `json:"-"`
	Children  []Decl `json:"children,omitempty"`
}

// SymbolHit is one occurrence of an identifier.
type SymbolHit struct {
	Line int
	Kind string // def or ref
	In   string // enclosing function/method, e.g. "method Login"
}

// Engine describes the active parser backend for diagnostics.
func Engine() string {
	if treeSitterAvailable() {
		return "tree-sitter"
	}
	return "heuristic (built without cgo; Go still uses go/ast)"
}

// Available reports whether lang can be parsed precisely in this build.
func Available(lang string) bool {
	switch lang {
	case "go":
		return true
	case "vue":
		return treeSitterAvailable()
	}
	return treeSitterAvailable() && tsSupports(lang)
}

// LangForExt maps a file extension to a syntax language id ("" if unknown).
func LangForExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".go":
		return "go"
	case ".ts", ".mts", ".cts":
		return "typescript"
	case ".tsx":
		return "tsx"
	case ".js", ".jsx", ".mjs", ".cjs":
		return "javascript"
	case ".vue":
		return "vue"
	case ".py", ".pyi":
		return "python"
	case ".java":
		return "java"
	case ".cs":
		return "csharp"
	case ".c":
		return "c"
	case ".h", ".hpp", ".hh", ".hxx", ".cpp", ".cc", ".cxx", ".c++":
		return "cpp"
	case ".rs":
		return "rust"
	case ".php":
		return "php"
	}
	return ""
}

// LangForPath is LangForExt applied to a file path.
func LangForPath(path string) string { return LangForExt(filepath.Ext(path)) }

// Outline returns the declarations of a source file.
func Outline(lang string, src []byte) ([]Decl, error) {
	if len(src) > MaxSourceBytes {
		return nil, fmt.Errorf("file is larger than %d bytes", MaxSourceBytes)
	}
	switch lang {
	case "go":
		return goOutline(src)
	case "vue":
		return vueOutline(src)
	}
	if !Available(lang) {
		return nil, ErrUnsupported
	}
	return tsOutline(lang, src)
}

// FindSymbol returns definitions and references of an exact identifier,
// ignoring comments and string literals.
func FindSymbol(lang string, src []byte, symbol string, ignoreCase bool) ([]SymbolHit, error) {
	if len(src) > MaxSourceBytes {
		return nil, fmt.Errorf("file is larger than %d bytes", MaxSourceBytes)
	}
	if lang == "vue" {
		return vueFindSymbol(src, symbol, ignoreCase)
	}
	if lang == "go" || !Available(lang) {
		return nil, ErrUnsupported // Go symbols are handled by go/ast in the code module
	}
	return tsFindSymbol(lang, src, symbol, ignoreCase)
}

// Flatten lists every declaration depth-first.
func Flatten(decls []Decl) []Decl {
	var out []Decl
	var walk func([]Decl)
	walk = func(ds []Decl) {
		for _, d := range ds {
			out = append(out, d)
			walk(d.Children)
		}
	}
	walk(decls)
	return out
}

// FindDecl locates declarations by name. name may be qualified with "." or
// "::" ("UserService.Login", "Guard.Resolve"); an unqualified name matches at
// any depth. Matching is exact, falling back to case-insensitive.
func FindDecl(decls []Decl, name string) []Decl {
	parts := splitQualified(name)
	if len(parts) == 0 {
		return nil
	}
	for _, fold := range []bool{false, true} {
		eq := func(a, b string) bool {
			if fold {
				return strings.EqualFold(a, b)
			}
			return a == b
		}
		var out []Decl
		var walk func(ds []Decl, path []string)
		walk = func(ds []Decl, path []string) {
			for _, d := range ds {
				p := append(append([]string(nil), path...), d.Name)
				if matchesTail(p, parts, eq) || (d.Receiver != "" && len(parts) == 2 && eq(strings.TrimLeft(d.Receiver, "*"), parts[0]) && eq(d.Name, parts[1])) {
					out = append(out, d)
				}
				walk(d.Children, p)
			}
		}
		walk(decls, nil)
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func splitQualified(name string) []string {
	name = strings.ReplaceAll(strings.TrimSpace(name), "::", ".")
	var parts []string
	for _, p := range strings.Split(name, ".") {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	return parts
}

func matchesTail(path, parts []string, eq func(a, b string) bool) bool {
	if len(parts) > len(path) {
		return false
	}
	off := len(path) - len(parts)
	for i := range parts {
		if !eq(path[off+i], parts[i]) {
			return false
		}
	}
	return true
}

// oneLine collapses whitespace and truncates to at most maxBytes bytes
// (UTF-8 safe), ending with "..." when cut.
func oneLine(s string, maxBytes int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes - 3
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + "..."
}
