package files

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/textenc"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxReadLinesCap = 2000
	maxDisplayLine  = 2000
	maxPathsPerRead = 20
)

type fileReadInput struct {
	Path      string   `json:"path,omitempty" jsonschema:"File to read: absolute path, or relative to the workspace root"`
	Paths     []string `json:"paths,omitempty" jsonschema:"Several files to read in one call (max 20); each gets up to max_lines"`
	StartLine int      `json:"start_line,omitempty" jsonschema:"1-based first line (default 1). Negative counts from the end: -50 returns the last 50 lines"`
	EndLine   int      `json:"end_line,omitempty" jsonschema:"1-based last line, inclusive (default: start_line + max_lines - 1)"`
	MaxLines  int      `json:"max_lines,omitempty" jsonschema:"Maximum lines returned per file (default 400, max 2000)"`
	Symbol    string   `json:"symbol,omitempty" jsonschema:"Return exactly this function/method/class: Login, UserService.Login or Guard.Resolve (Go receiver). Needs a single path"`
}

func (m *Module) registerFileRead(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "file_read",
		Description: "Use instead of Get-Content/cat/type. Reads text files with line numbers, auto-detecting encoding " +
			"(UTF-8, UTF-8 BOM, UTF-16, GBK) so Chinese text never comes back garbled. Supports line ranges, tail " +
			"(start_line: -50), several files per call (paths) and reading exactly one function/class by name (symbol). The header shows encoding, " +
			"line endings, total lines and a sha you can pass to file_edit as expected_sha. " +
			"Example: {path: \"src/app.ts\", start_line: 120, end_line: 180} or {path: \"src/user.service.ts\", symbol: \"UserService.login\"}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Read File",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleFileRead)
}

func (m *Module) handleFileRead(_ context.Context, _ *mcp.CallToolRequest, in fileReadInput) (*mcp.CallToolResult, any, error) {
	paths := append([]string(nil), in.Paths...)
	if strings.TrimSpace(in.Path) != "" {
		paths = append([]string{in.Path}, paths...)
	}
	if len(paths) == 0 {
		return mcpkit.ErrorWithHints("path is required", "pass path for one file or paths for several"), nil, nil
	}
	if strings.TrimSpace(in.Symbol) != "" && len(paths) != 1 {
		return mcpkit.ErrorWithHints("symbol needs exactly one path", "pass path with the file that defines the symbol (code_find_symbol finds it)"), nil, nil
	}
	if len(paths) > maxPathsPerRead {
		return mcpkit.ErrorWithHints(fmt.Sprintf("too many paths (%d); at most %d per call", len(paths), maxPathsPerRead)), nil, nil
	}
	maxLines := in.MaxLines
	if maxLines <= 0 {
		maxLines = m.maxReadLines()
	}
	maxLines = min(maxLines, maxReadLinesCap)
	if in.EndLine > 0 && in.StartLine > 0 && in.EndLine < in.StartLine {
		return mcpkit.ErrorWithHints(fmt.Sprintf("end_line (%d) is before start_line (%d)", in.EndLine, in.StartLine)), nil, nil
	}

	budget := m.maxOutputBytes()
	perFile := budget / len(paths)
	var out strings.Builder
	for i, p := range paths {
		section, err := m.readOne(p, in.StartLine, in.EndLine, maxLines, perFile, strings.TrimSpace(in.Symbol))
		if err != nil {
			if len(paths) == 1 {
				return err, nil, nil
			}
			section = fmt.Sprintf("==> %s\n[error] %s\n", p, errorText(err))
		}
		if i > 0 {
			out.WriteByte('\n')
		}
		out.WriteString(section)
	}
	return mcpkit.Text(out.String(), budget), nil, nil
}

func errorText(res *mcp.CallToolResult) string {
	if res == nil || len(res.Content) == 0 {
		return "unknown error"
	}
	if tc, ok := res.Content[0].(*mcp.TextContent); ok {
		return tc.Text
	}
	return "unknown error"
}

// readOne renders one file section, or returns a tool error result.
func (m *Module) readOne(input string, startLine, endLine, maxLines, budget int, symbol string) (string, *mcp.CallToolResult) {
	resolved, err := m.guard.ResolveExisting(input)
	if err != nil {
		return "", mcpkit.ErrorWithHints(err.Error(), "use file_find to locate files by name")
	}
	data, _, err := m.readLimited(resolved)
	if err != nil {
		if errors.Is(err, errIsDir) {
			return "", mcpkit.ErrorWithHints(fmt.Sprintf("%s is a directory", resolved), "use file_find or project_map to list directories")
		}
		return "", mcpkit.ErrorWithHints(fmt.Sprintf("read %s: %v", resolved, err), docToolHint(resolved))
	}
	text, info, err := textenc.Decode(data)
	if err != nil {
		hint := docToolHint(resolved)
		if hint == "" {
			hint = "the file is not text; use doc_extract/table_inspect for documents"
		}
		return "", mcpkit.ErrorWithHints(fmt.Sprintf("%s: %v", resolved, err), hint)
	}

	lines := splitLines(text)
	symbolNote := ""
	if symbol != "" {
		d, res := locateSymbol(resolved, text, symbol)
		if res != nil {
			return "", res
		}
		startLine, endLine = d.StartLine, d.EndLine
		maxLines = min(max(maxLines, endLine-startLine+1), maxReadLinesCap)
		symbolNote = fmt.Sprintf("[symbol %s: %s, lines %d-%d]\n", symbol, d.Kind, d.StartLine, d.EndLine)
	}
	total := len(lines)

	from := startLine
	switch {
	case from < 0:
		from = max(total+from+1, 1)
	case from == 0:
		from = 1
	}
	to := endLine
	if to <= 0 || to > total {
		to = total
	}
	if to-from+1 > maxLines {
		to = from + maxLines - 1
	}

	var b strings.Builder
	fmt.Fprintf(&b, "==> %s  [%s | %d lines | sha %s]\n", resolved, info.Label(), total, shortSHA(data))
	b.WriteString(symbolNote)
	if info.Lossy {
		b.WriteString("[warning] some bytes could not be decoded and show as U+FFFD; file_edit will refuse to modify this file\n")
	}
	if total == 0 {
		b.WriteString("(empty file)\n")
		return b.String(), nil
	}
	if from > total {
		fmt.Fprintf(&b, "[start_line %d is past the end; the file has %d lines]\n", from, total)
		return b.String(), nil
	}

	width := len(strconv.Itoa(to))
	shownTo := from - 1
	for n := from; n <= to; n++ {
		line := lines[n-1]
		if len(line) > maxDisplayLine {
			line = truncateRunes(line, maxDisplayLine) + fmt.Sprintf(" … [line truncated, %d bytes total]", len(lines[n-1]))
		}
		entry := fmt.Sprintf("%*d\t%s\n", width, n, line)
		if b.Len()+len(entry) > budget-160 && n > from {
			break
		}
		b.WriteString(entry)
		shownTo = n
	}

	switch {
	case shownTo < total:
		fmt.Fprintf(&b, "[lines %d-%d of %d; continue with start_line=%d]", from, shownTo, total, shownTo+1)
		if shownTo < to {
			b.WriteString(" (output budget reached)")
		}
		if isCodeFile(resolved) && from == 1 {
			b.WriteString("\n[tip] code_outline shows this file's functions/types with line ranges, so you can read only what you need")
		}
		b.WriteByte('\n')
	case from > 1:
		fmt.Fprintf(&b, "[lines %d-%d of %d]\n", from, shownTo, total)
	}
	return b.String(), nil
}

// splitLines splits on \n and drops a trailing \r from each line; a final
// newline does not produce an extra empty line.
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}

func truncateRunes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func isCodeFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".vue", ".py", ".rs", ".java", ".kt", ".cs",
		".c", ".h", ".cpp", ".cc", ".hpp", ".php", ".rb", ".swift", ".scala", ".dart":
		return true
	}
	return false
}
