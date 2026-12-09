package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/florune/anvil-mcp/internal/fsutil"
	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/textdiff"
	"github.com/florune/anvil-mcp/internal/textenc"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type editOp struct {
	Old        string `json:"old" jsonschema:"Exact existing text to replace. Must occur exactly once unless replace_all is true. Copy it from file_read output without the line-number prefix"`
	New        string `json:"new" jsonschema:"Replacement text (may be empty to delete)"`
	ReplaceAll bool   `json:"replace_all,omitempty" jsonschema:"Replace every occurrence instead of requiring a unique match"`
}

type fileEditInput struct {
	Path        string   `json:"path" jsonschema:"File to edit: absolute path, or relative to the workspace root"`
	Old         string   `json:"old,omitempty" jsonschema:"Shorthand for a single edit: exact text to replace"`
	New         string   `json:"new,omitempty" jsonschema:"Shorthand for a single edit: replacement text"`
	ReplaceAll  bool     `json:"replace_all,omitempty" jsonschema:"Shorthand for a single edit: replace every occurrence"`
	Edits       []editOp `json:"edits,omitempty" jsonschema:"Several edits applied in order to the same file; either all succeed or nothing is written"`
	ExpectedSHA string   `json:"expected_sha,omitempty" jsonschema:"Optional sha from file_read; the edit is refused if the file changed since"`
	DryRun      bool     `json:"dry_run,omitempty" jsonschema:"Preview the diff without writing (default false: the edit is written)"`
}

type fileEditOutput struct {
	File         string   `json:"file"`
	Applied      bool     `json:"applied"`
	DryRun       bool     `json:"dry_run,omitempty"`
	Encoding     string   `json:"encoding"`
	Replacements int      `json:"replacements"`
	SHA          string   `json:"sha,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
	Diff         string   `json:"diff"`
}

func (m *Module) registerFileEdit(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "file_edit",
		Description: "Use instead of Set-Content/Out-File/sed for changing existing files. Replaces exact text (old -> new) and writes the file back " +
			"in its ORIGINAL encoding, BOM and line endings (GBK, UTF-16 and CRLF files stay intact). old must match exactly once " +
			"(or set replace_all); \\n in old/new matches CRLF files too. Several edits can be sent at once via edits[]; all apply or none. " +
			"Writes immediately and returns a diff (dry_run=true to preview). If old is not found, the error shows the closest actual text to copy. " +
			"Example: {path: \"main.go\", old: \"port := 8080\", new: \"port := 9090\"}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Edit File",
			ReadOnlyHint:    false,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  false,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleFileEdit)
}

func (m *Module) handleFileEdit(_ context.Context, _ *mcp.CallToolRequest, in fileEditInput) (*mcp.CallToolResult, any, error) {
	edits := in.Edits
	if in.Old != "" || in.New != "" {
		edits = append([]editOp{{Old: in.Old, New: in.New, ReplaceAll: in.ReplaceAll}}, edits...)
	}
	if len(edits) == 0 {
		return mcpkit.ErrorWithHints("no edits given", "pass old/new for one change or edits:[{old,new}] for several", "to create or fully replace a file use file_write"), nil, nil
	}

	resolved, err := m.guard.ResolveExisting(in.Path)
	if err != nil {
		hint := "use file_find to locate the file"
		if errors.Is(err, errIsDir) {
			hint = ""
		}
		return mcpkit.ErrorWithHints(err.Error(), hint, "to create a new file use file_write"), nil, nil
	}
	if _, err := m.guard.ResolveForWrite(resolved); err != nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("write path rejected: %v", err)), nil, nil
	}
	data, info, err := m.readLimited(resolved)
	if err != nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("read %s: %v", resolved, err), docToolHint(resolved)), nil, nil
	}

	fullSHA := sha256.Sum256(data)
	if exp := strings.ToLower(strings.TrimSpace(in.ExpectedSHA)); exp != "" {
		if !strings.HasPrefix(hex.EncodeToString(fullSHA[:]), exp) {
			return mcpkit.ErrorWithHints("file changed since it was read (expected_sha does not match)", "call file_read again and redo the edit against the current content"), nil, nil
		}
	}

	text, enc, err := textenc.Decode(data)
	if err != nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("%s: %v", resolved, err), docToolHint(resolved)), nil, nil
	}
	if enc.Lossy || !textenc.RoundTrips(data) {
		return mcpkit.ErrorWithHints(fmt.Sprintf("refusing to edit %s: it cannot be re-encoded byte-for-byte as %s, so writing it back would corrupt bytes", resolved, enc.Label()),
			"the file probably mixes encodings; fix it manually or rewrite it fully with file_write"), nil, nil
	}

	cur := text
	total := 0
	for i, e := range edits {
		next, n, res := applyEdit(cur, e, enc, i, len(edits))
		if res != nil {
			return res, nil, nil
		}
		cur = next
		total += n
	}

	out := fileEditOutput{File: resolved, Encoding: enc.Label(), Replacements: total, DryRun: in.DryRun}
	if cur == text {
		out.Warnings = append(out.Warnings, "the edits produced no change (new equals old)")
		return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
	}

	newBytes, err := textenc.Encode(cur, enc)
	if err != nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("cannot encode the edited text as %s: %v", enc.Encoding, err),
			"the new text contains characters this encoding cannot represent; use characters supported by "+enc.Encoding+" or convert the file to UTF-8 with file_write"), nil, nil
	}
	out.Diff = textdiff.Unified(filepath.Base(resolved), textenc.ToEOL(text, "\n"), textenc.ToEOL(cur, "\n"))
	out.Warnings = append(out.Warnings, syntaxWarnings(resolved, data, newBytes)...)
	sum := sha256.Sum256(newBytes)
	out.SHA = hex.EncodeToString(sum[:])[:12]

	if !in.DryRun {
		if err := fsutil.AtomicWrite(resolved, newBytes, info.Mode().Perm()); err != nil {
			return mcpkit.ErrorWithHints(fmt.Sprintf("write %s: %v", resolved, err), "the file may be locked by another program (editor, IDE, running process)"), nil, nil
		}
		out.Applied = true
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

// applyEdit performs one replacement. Returns the new text, the number of
// replacements, or a tool error explaining how to fix the edit.
func applyEdit(cur string, e editOp, enc textenc.Info, idx, count int) (string, int, *mcp.CallToolResult) {
	label := ""
	if count > 1 {
		label = fmt.Sprintf("edit %d of %d: ", idx+1, count)
	}
	if e.Old == "" {
		return "", 0, mcpkit.ErrorWithHints(label+"old is empty", "old must be existing text to replace; to create or overwrite a whole file use file_write")
	}
	if e.Old == e.New {
		return "", 0, mcpkit.ErrorWithHints(label + "old and new are identical; nothing to change")
	}

	matched, n := "", 0
	for _, v := range eolVariants(e.Old) {
		if c := strings.Count(cur, v); c > 0 {
			matched, n = v, c
			break
		}
	}
	if n == 0 {
		msg, hints := diagnoseMissing(cur, e.Old)
		return "", 0, mcpkit.ErrorWithHints(label+msg, hints...)
	}
	if n > 1 && !e.ReplaceAll {
		lines := occurrenceLines(cur, matched, 10)
		return "", 0, mcpkit.ErrorWithHints(fmt.Sprintf("%sold matches %d places (lines %s); it must be unique", label, n, joinInts(lines)),
			"include more surrounding lines in old so it matches only one place", "or set replace_all: true to change every occurrence")
	}

	eol := enc.PreferredEOL("\n")
	switch {
	case strings.Contains(matched, "\r\n"):
		eol = "\r\n"
	case strings.Contains(matched, "\n"):
		eol = "\n"
	}
	repl := textenc.ToEOL(e.New, eol)
	if e.ReplaceAll {
		return strings.ReplaceAll(cur, matched, repl), n, nil
	}
	return strings.Replace(cur, matched, repl, 1), 1, nil
}

func eolVariants(s string) []string {
	out := []string{s}
	for _, v := range []string{textenc.ToEOL(s, "\r\n"), textenc.ToEOL(s, "\n")} {
		if v != out[0] && (len(out) == 1 || v != out[1]) {
			out = append(out, v)
		}
	}
	return out
}

func occurrenceLines(text, sub string, limit int) []int {
	var lines []int
	off := 0
	for len(lines) < limit {
		i := strings.Index(text[off:], sub)
		if i < 0 {
			break
		}
		pos := off + i
		lines = append(lines, strings.Count(text[:pos], "\n")+1)
		off = pos + max(len(sub), 1)
	}
	return lines
}

func joinInts(xs []int) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = fmt.Sprint(x)
	}
	return strings.Join(parts, ", ")
}

var lineNumberPrefix = regexp.MustCompile(`^\s*\d+(\t|: |\| |→)`)

// diagnoseMissing explains why old was not found and shows the closest
// actual text so the model can copy it verbatim on the next call.
func diagnoseMissing(cur, old string) (string, []string) {
	oldLines := splitLines(old)
	fileLines := splitLines(cur)

	// 1. Line-number prefixes copied from read output.
	if len(oldLines) > 0 {
		prefixed := 0
		for _, l := range oldLines {
			if lineNumberPrefix.MatchString(l) {
				prefixed++
			}
		}
		if prefixed == len(oldLines) {
			return "old was not found: it looks like it includes line-number prefixes from file_read output",
				[]string{"remove the leading \"<number><tab>\" from every line of old and new"}
		}
	}

	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	type nl struct {
		no   int
		text string
	}
	var fileNorm []nl
	for i, l := range fileLines {
		if t := norm(l); t != "" {
			fileNorm = append(fileNorm, nl{i + 1, t})
		}
	}
	var oldNorm []string
	for _, l := range oldLines {
		if t := norm(l); t != "" {
			oldNorm = append(oldNorm, t)
		}
	}
	if len(oldNorm) == 0 {
		return "old was not found and contains only whitespace", []string{"old must contain the actual text to replace"}
	}

	// 2. Same text, different whitespace/indentation.
	for i := 0; i+len(oldNorm) <= len(fileNorm); i++ {
		ok := true
		for j := range oldNorm {
			if fileNorm[i+j].text != oldNorm[j] {
				ok = false
				break
			}
		}
		if ok {
			from, to := fileNorm[i].no, fileNorm[i+len(oldNorm)-1].no
			return fmt.Sprintf("old was not found exactly, but the same text with different whitespace/indentation is at lines %d-%d", from, to),
				[]string{"copy old exactly from this actual text (tabs vs spaces matter):\n" + excerpt(fileLines, from, to, 40)}
		}
	}

	// 3. Partial match: where does the first line occur, and where does it diverge?
	bestStart, bestLen := -1, 0
	for i := range fileNorm {
		if fileNorm[i].text != oldNorm[0] && !strings.Contains(fileNorm[i].text, oldNorm[0]) {
			continue
		}
		k := 1
		for k < len(oldNorm) && i+k < len(fileNorm) && fileNorm[i+k].text == oldNorm[k] {
			k++
		}
		if k > bestLen {
			bestStart, bestLen = i, k
		}
	}
	if bestStart >= 0 {
		from := fileNorm[bestStart].no
		if bestLen < len(oldNorm) && bestStart+bestLen < len(fileNorm) {
			diverge := fileNorm[bestStart+bestLen].no
			return fmt.Sprintf("old was not found; its first %d line(s) match at line %d but line %d of old differs from the file", bestLen, from, bestLen+1),
				[]string{
					fmt.Sprintf("old line %d:  %s", bestLen+1, strings.TrimSpace(oldLines[nonBlankIndex(oldLines, bestLen)])),
					fmt.Sprintf("file line %d: %s", diverge, strings.TrimSpace(fileLines[diverge-1])),
					"actual text around there:\n" + excerpt(fileLines, from, min(diverge+2, len(fileLines)), 40),
				}
		}
		return fmt.Sprintf("old was not found; its first line occurs at line %d but the rest does not match", from),
			[]string{"actual text there:\n" + excerpt(fileLines, from, min(from+len(oldLines)+2, len(fileLines)), 40)}
	}

	// 4. Case differences.
	if idx := strings.Index(strings.ToLower(cur), strings.ToLower(old)); idx >= 0 {
		line := strings.Count(cur[:idx], "\n") + 1
		return fmt.Sprintf("old was not found, but a case-insensitive match exists at line %d", line),
			[]string{"letter case must match exactly:\n" + excerpt(fileLines, line, min(line+len(oldLines)-1, len(fileLines)), 20)}
	}

	return "old was not found in the file", []string{"call file_read to see the current content; the file may differ from what you expect", "use fast_search to find where the text lives"}
}

func nonBlankIndex(lines []string, n int) int {
	seen := 0
	for i, l := range lines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if seen == n {
			return i
		}
		seen++
	}
	return len(lines) - 1
}

func excerpt(lines []string, from, to, maxLines int) string {
	if to-from+1 > maxLines {
		to = from + maxLines - 1
	}
	var b strings.Builder
	for n := from; n <= to && n <= len(lines); n++ {
		fmt.Fprintf(&b, "%d\t%s\n", n, lines[n-1])
	}
	return strings.TrimRight(b.String(), "\n")
}
