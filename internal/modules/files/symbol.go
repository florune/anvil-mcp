package files

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/syntax"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// locateSymbol finds the line range of a declaration for file_read's symbol mode.
func locateSymbol(path, text, symbol string) (syntax.Decl, *mcp.CallToolResult) {
	lang := syntax.LangForPath(path)
	if lang == "" {
		return syntax.Decl{}, mcpkit.ErrorWithHints(fmt.Sprintf("symbol lookup is not available for %s files", filepath.Ext(path)),
			"use fast_search to find the line, then file_read with start_line/end_line")
	}
	decls, err := syntax.Outline(lang, []byte(text))
	if err != nil {
		if errors.Is(err, syntax.ErrUnsupported) {
			return syntax.Decl{}, mcpkit.ErrorWithHints("this build has no syntax engine for "+lang+" ("+syntax.Engine()+")",
				"use code_outline to get the line range, then file_read with start_line/end_line")
		}
		return syntax.Decl{}, mcpkit.ErrorWithHints("parse failed: " + err.Error())
	}
	matches := syntax.FindDecl(decls, symbol)
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return syntax.Decl{}, mcpkit.ErrorWithHints(fmt.Sprintf("no declaration named %q in %s", symbol, filepath.Base(path)), nearDeclNames(decls, symbol))
	default:
		var where []string
		for _, d := range matches {
			where = append(where, fmt.Sprintf("%s %s (lines %d-%d)", d.Kind, d.Name, d.StartLine, d.EndLine))
		}
		return syntax.Decl{}, mcpkit.ErrorWithHints(fmt.Sprintf("%q matches %d declarations: %s", symbol, len(matches), strings.Join(where, "; ")),
			"qualify it, e.g. ClassName.method, or use start_line/end_line")
	}
}

func nearDeclNames(decls []syntax.Decl, want string) string {
	type cand struct {
		name string
		d    int
	}
	last := want
	if i := strings.LastIndexAny(want, ".:"); i >= 0 {
		last = want[i+1:]
	}
	var cs []cand
	seen := map[string]bool{}
	for _, d := range syntax.Flatten(decls) {
		if d.Name == "" || seen[d.Name] {
			continue
		}
		seen[d.Name] = true
		cs = append(cs, cand{d.Name, levenshtein(strings.ToLower(last), strings.ToLower(d.Name))})
	}
	if len(cs) == 0 {
		return "the file has no declarations the parser recognizes; use code_outline"
	}
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].d < cs[j].d })
	var names []string
	for i := 0; i < len(cs) && i < 6; i++ {
		names = append(names, cs[i].name)
	}
	return "closest declarations: " + strings.Join(names, ", ")
}
