package files

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
)

func newMod(t *testing.T) (*Module, string) {
	t.Helper()
	root := t.TempDir()
	g, err := security.NewGuard([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	g.SetBase(root)
	cfg := config.Default()
	return New(cfg.Files, cfg.Security, g), root
}

func text(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil || len(res.Content) == 0 {
		t.Fatal("empty result")
	}
	return res.Content[0].(*mcp.TextContent).Text
}

func decode[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", text(t, res))
	}
	var v T
	if err := json.Unmarshal([]byte(text(t, res)), &v); err != nil {
		t.Fatalf("decode: %v\n%s", err, text(t, res))
	}
	return v
}

func put(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func gbk(t *testing.T, s string) []byte {
	b, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func utf16le(t *testing.T, s string) []byte {
	b, err := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().Bytes([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var bg = context.Background()

// ---------- file_read ----------

func TestFileReadEncodingsRangesAndHints(t *testing.T) {
	m, root := newMod(t)
	put(t, filepath.Join(root, "gbk.txt"), gbk(t, "第一行\r\n第二行\r\n第三行\r\n"))
	res, _, _ := m.handleFileRead(bg, nil, fileReadInput{Path: "gbk.txt"})
	out := text(t, res)
	if res.IsError || !strings.Contains(out, "第二行") || !strings.Contains(out, "gbk, crlf") || !strings.Contains(out, "| 3 lines |") {
		t.Fatalf("gbk read:\n%s", out)
	}
	if strings.Contains(out, "\r") {
		t.Fatal("carriage returns must not leak into displayed lines")
	}

	var lines []string
	for i := 1; i <= 50; i++ {
		lines = append(lines, "line "+string(rune('a'+i%26)))
	}
	put(t, filepath.Join(root, "src", "big.go"), []byte(strings.Join(lines, "\n")+"\n"))
	res, _, _ = m.handleFileRead(bg, nil, fileReadInput{Path: "src/big.go", MaxLines: 10})
	out = text(t, res)
	if !strings.Contains(out, "continue with start_line=11") || !strings.Contains(out, "code_outline") {
		t.Fatalf("continuation hint missing:\n%s", out)
	}
	res, _, _ = m.handleFileRead(bg, nil, fileReadInput{Path: "src/big.go", StartLine: -3})
	out = text(t, res)
	if !strings.Contains(out, "48\t") || !strings.Contains(out, "50\t") || strings.Contains(out, "47\t") {
		t.Fatalf("tail read wrong:\n%s", out)
	}
	res, _, _ = m.handleFileRead(bg, nil, fileReadInput{Path: "src/big.go", StartLine: 20, EndLine: 22})
	out = text(t, res)
	if !strings.Contains(out, "20\t") || !strings.Contains(out, "22\t") || strings.Contains(out, "23\t") || !strings.Contains(out, "[lines 20-22 of 50") {
		t.Fatalf("range read wrong:\n%s", out)
	}

	// Multi-file with one missing: per-file error, not a failed call.
	res, _, _ = m.handleFileRead(bg, nil, fileReadInput{Paths: []string{"gbk.txt", "nope.txt"}})
	out = text(t, res)
	if res.IsError || !strings.Contains(out, "第一行") || !strings.Contains(out, "[error]") {
		t.Fatalf("multi read:\n%s", out)
	}

	put(t, filepath.Join(root, "img.png"), []byte{0x89, 'P', 'N', 'G', 0, 0, 0, 0})
	res, _, _ = m.handleFileRead(bg, nil, fileReadInput{Path: "img.png"})
	if !res.IsError || !strings.Contains(text(t, res), "image") {
		t.Fatalf("binary should error with hint: %s", text(t, res))
	}
	res, _, _ = m.handleFileRead(bg, nil, fileReadInput{Path: "src"})
	if !res.IsError || !strings.Contains(text(t, res), "directory") {
		t.Fatalf("dir should error: %s", text(t, res))
	}
	res, _, _ = m.handleFileRead(bg, nil, fileReadInput{Path: "gbk.tx"})
	if !res.IsError || !strings.Contains(text(t, res), "gbk.txt") {
		t.Fatalf("missing file should suggest gbk.txt: %s", text(t, res))
	}
}

// ---------- file_edit ----------

func TestFileEditPreservesEncodingBOMAndEOL(t *testing.T) {
	m, root := newMod(t)

	// GBK + CRLF: multi-line old written with \n still matches.
	p := filepath.Join(root, "legacy.cs")
	put(t, p, gbk(t, "// 旧注释\r\nint a = 1;\r\nint b = 2;\r\n"))
	res, _, _ := m.handleFileEdit(bg, nil, fileEditInput{Path: p, Old: "int a = 1;\nint b = 2;", New: "int a = 10;\nint b = 20;\nint c = 30;"})
	out := decode[fileEditOutput](t, res)
	if !out.Applied || out.Replacements != 1 || !strings.Contains(out.Encoding, "gbk") {
		t.Fatalf("gbk edit: %+v", out)
	}
	got, _ := os.ReadFile(p)
	if want := gbk(t, "// 旧注释\r\nint a = 10;\r\nint b = 20;\r\nint c = 30;\r\n"); !bytes.Equal(got, want) {
		t.Fatalf("gbk bytes:\n got %q\nwant %q", got, want)
	}

	// UTF-8 BOM + CRLF.
	p = filepath.Join(root, "bom.cs")
	put(t, p, append([]byte{0xEF, 0xBB, 0xBF}, []byte("class A {\r\n    void F() {}\r\n}\r\n")...))
	res, _, _ = m.handleFileEdit(bg, nil, fileEditInput{Path: p, Old: "void F() {}", New: "void F() {\n        Log(\"中文\");\n    }"})
	decode[fileEditOutput](t, res)
	got, _ = os.ReadFile(p)
	want := append([]byte{0xEF, 0xBB, 0xBF}, []byte("class A {\r\n    void F() {\r\n        Log(\"中文\");\r\n    }\r\n}\r\n")...)
	if !bytes.Equal(got, want) {
		t.Fatalf("bom bytes:\n got %q\nwant %q", got, want)
	}

	// UTF-16LE with BOM.
	p = filepath.Join(root, "res.rc")
	put(t, p, utf16le(t, "NAME=旧\r\n"))
	res, _, _ = m.handleFileEdit(bg, nil, fileEditInput{Path: p, Old: "旧", New: "新"})
	decode[fileEditOutput](t, res)
	got, _ = os.ReadFile(p)
	if !bytes.Equal(got, utf16le(t, "NAME=新\r\n")) {
		t.Fatalf("utf16 bytes: %x", got)
	}
}

func TestFileEditAtomicMultiEditAndUniqueness(t *testing.T) {
	m, root := newMod(t)
	p := filepath.Join(root, "a.txt")
	orig := "x = 1\ny = 2\nx = 1\n"
	put(t, p, []byte(orig))

	// Non-unique match lists the lines.
	res, _, _ := m.handleFileEdit(bg, nil, fileEditInput{Path: p, Old: "x = 1", New: "x = 3"})
	if !res.IsError || !strings.Contains(text(t, res), "lines 1, 3") || !strings.Contains(text(t, res), "replace_all") {
		t.Fatalf("expected uniqueness error: %s", text(t, res))
	}
	// Second edit fails -> nothing written.
	res, _, _ = m.handleFileEdit(bg, nil, fileEditInput{Path: p, Edits: []editOp{{Old: "y = 2", New: "y = 5"}, {Old: "missing", New: "z"}}})
	if !res.IsError || !strings.Contains(text(t, res), "edit 2 of 2") {
		t.Fatalf("expected edit 2 failure: %s", text(t, res))
	}
	if b, _ := os.ReadFile(p); string(b) != orig {
		t.Fatalf("file modified despite failure: %q", b)
	}
	// replace_all + a second edit in one call.
	res, _, _ = m.handleFileEdit(bg, nil, fileEditInput{Path: p, Edits: []editOp{{Old: "x = 1", New: "x = 9", ReplaceAll: true}, {Old: "y = 2", New: "y = 8"}}})
	out := decode[fileEditOutput](t, res)
	if out.Replacements != 3 {
		t.Fatalf("replacements = %d", out.Replacements)
	}
	if b, _ := os.ReadFile(p); string(b) != "x = 9\ny = 8\nx = 9\n" {
		t.Fatalf("content: %q", b)
	}
}

func TestFileEditDiagnostics(t *testing.T) {
	m, root := newMod(t)
	p := filepath.Join(root, "svc.go")
	src := "package svc\n\nfunc Start() {\n\tport := 8080\n\tlisten(port)\n}\n"
	put(t, p, []byte(src))

	cases := []struct {
		name string
		old  string
		want []string
	}{
		{"indentation differs", "func Start() {\n    port := 8080\n    listen(port)\n}", []string{"different whitespace", "lines 3-6", "\tport := 8080"}},
		{"diverges mid-way", "func Start() {\n\tport := 8080\n\tserve(port)\n}", []string{"first 2 line(s) match at line 3", "old line 3", "file line 5", "listen(port)"}},
		{"line number prefixes", "3\tfunc Start() {\n4\t\tport := 8080", []string{"line-number prefixes"}},
		{"case differs", "PORT := 8080", []string{"case-insensitive match exists at line 4"}},
		{"absent", "nothing like this", []string{"not found", "file_read"}},
	}
	for _, c := range cases {
		res, _, _ := m.handleFileEdit(bg, nil, fileEditInput{Path: p, Old: c.old, New: "x"})
		if !res.IsError {
			t.Fatalf("%s: expected error", c.name)
		}
		msg := text(t, res)
		for _, w := range c.want {
			if !strings.Contains(msg, w) {
				t.Errorf("%s: missing %q in:\n%s", c.name, w, msg)
			}
		}
	}
	if b, _ := os.ReadFile(p); string(b) != src {
		t.Fatal("failed edits must not modify the file")
	}
}

func TestFileEditSHADryRunSyntaxAndLossy(t *testing.T) {
	m, root := newMod(t)
	p := filepath.Join(root, "cfg.json")
	put(t, p, []byte("{\"a\": 1}\n"))

	res, _, _ := m.handleFileEdit(bg, nil, fileEditInput{Path: p, Old: "1", New: "2", ExpectedSHA: "deadbeef"})
	if !res.IsError || !strings.Contains(text(t, res), "changed since") {
		t.Fatalf("sha mismatch expected: %s", text(t, res))
	}
	res, _, _ = m.handleFileEdit(bg, nil, fileEditInput{Path: p, Old: "1", New: "2", DryRun: true})
	out := decode[fileEditOutput](t, res)
	if out.Applied || !strings.Contains(out.Diff, "+{\"a\": 2}") {
		t.Fatalf("dry run: %+v", out)
	}
	if b, _ := os.ReadFile(p); string(b) != "{\"a\": 1}\n" {
		t.Fatal("dry run wrote the file")
	}
	res, _, _ = m.handleFileEdit(bg, nil, fileEditInput{Path: p, Old: "1}", New: "1"})
	out = decode[fileEditOutput](t, res)
	if !out.Applied || len(out.Warnings) == 0 || !strings.Contains(out.Warnings[0], "no longer parses") {
		t.Fatalf("syntax warning expected: %+v", out)
	}

	// Mixed/invalid bytes after a UTF-8 BOM cannot round-trip: refuse.
	q := filepath.Join(root, "broken.txt")
	put(t, q, append([]byte{0xEF, 0xBB, 0xBF}, 'a', 0xC3, 0x28, '\n'))
	res, _, _ = m.handleFileEdit(bg, nil, fileEditInput{Path: q, Old: "a", New: "b"})
	if !res.IsError || !strings.Contains(text(t, res), "refusing to edit") {
		t.Fatalf("lossy file must be refused: %s", text(t, res))
	}
}

// ---------- file_write ----------

func TestFileWriteCreateOverwriteEncodings(t *testing.T) {
	m, root := newMod(t)

	res, _, _ := m.handleFileWrite(bg, nil, fileWriteInput{Path: "new/dir/notes.md", Content: "# 标题\n内容\n"})
	out := decode[fileWriteOutput](t, res)
	if !out.Created || out.Lines != 2 || !strings.HasPrefix(out.Encoding, "utf-8, lf") {
		t.Fatalf("create: %+v", out)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "new", "dir", "notes.md")); string(b) != "# 标题\n内容\n" {
		t.Fatalf("content: %q", b)
	}

	res, _, _ = m.handleFileWrite(bg, nil, fileWriteInput{Path: "new/dir/notes.md", Content: "x"})
	if !res.IsError || !strings.Contains(text(t, res), "overwrite: true") {
		t.Fatalf("overwrite guard: %s", text(t, res))
	}

	// Overwrite keeps GBK + CRLF of the existing file.
	p := filepath.Join(root, "legacy.txt")
	put(t, p, gbk(t, "旧\r\n"))
	res, _, _ = m.handleFileWrite(bg, nil, fileWriteInput{Path: p, Content: "新的\n第二行\n", Overwrite: true})
	out = decode[fileWriteOutput](t, res)
	if b, _ := os.ReadFile(p); !bytes.Equal(b, gbk(t, "新的\r\n第二行\r\n")) {
		t.Fatalf("gbk overwrite bytes: %q (%+v)", b, out)
	}
	if !strings.Contains(out.Diff, "+新的") {
		t.Fatalf("diff missing: %+v", out)
	}

	// Explicit encoding/eol.
	res, _, _ = m.handleFileWrite(bg, nil, fileWriteInput{Path: "run.ps1", Content: "Write-Host 中文\n", Encoding: "utf-8-bom", EOL: "crlf"})
	decode[fileWriteOutput](t, res)
	if b, _ := os.ReadFile(filepath.Join(root, "run.ps1")); !bytes.Equal(b, append([]byte{0xEF, 0xBB, 0xBF}, []byte("Write-Host 中文\r\n")...)) {
		t.Fatalf("explicit encoding bytes: %q", b)
	}
	// .bat defaults to CRLF.
	res, _, _ = m.handleFileWrite(bg, nil, fileWriteInput{Path: "go.bat", Content: "@echo off\necho hi\n"})
	decode[fileWriteOutput](t, res)
	if b, _ := os.ReadFile(filepath.Join(root, "go.bat")); string(b) != "@echo off\r\necho hi\r\n" {
		t.Fatalf("bat eol: %q", b)
	}
	// Sibling majority: CRLF .cs files make a new .cs CRLF.
	put(t, filepath.Join(root, "cs", "A.cs"), []byte("a\r\nb\r\n"))
	put(t, filepath.Join(root, "cs", "B.cs"), []byte("a\r\nb\r\n"))
	res, _, _ = m.handleFileWrite(bg, nil, fileWriteInput{Path: "cs/C.cs", Content: "x\ny\n"})
	decode[fileWriteOutput](t, res)
	if b, _ := os.ReadFile(filepath.Join(root, "cs", "C.cs")); string(b) != "x\r\ny\r\n" {
		t.Fatalf("sibling eol: %q", b)
	}

	res, _, _ = m.handleFileWrite(bg, nil, fileWriteInput{Path: "../escape.txt", Content: "x"})
	if !res.IsError {
		t.Fatal("writing outside roots must fail")
	}
}

// ---------- file_find ----------

func TestFileFind(t *testing.T) {
	m, root := newMod(t)
	for _, f := range []string{"src/ui/LoginDialog.cs", "src/ui/MainWindow.cs", "src/api/user.ts", "src/api/order.ts",
		"node_modules/pkg/index.ts", "docs/readme.md", "bin/Debug/app.exe"} {
		put(t, filepath.Join(root, filepath.FromSlash(f)), []byte("x"))
	}
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(filepath.Join(root, "src", "api", "user.ts"), old, old)

	find := func(in fileFindInput) fileFindOutput {
		res, _, _ := m.handleFileFind(bg, nil, in)
		return decode[fileFindOutput](t, res)
	}
	paths := func(o fileFindOutput) string {
		var ps []string
		for _, e := range o.Entries {
			ps = append(ps, filepath.ToSlash(e.Path))
		}
		return strings.Join(ps, ",")
	}

	if got := paths(find(fileFindInput{Pattern: "*Dialog*.cs"})); got != "src/ui/LoginDialog.cs" {
		t.Errorf("name glob: %s", got)
	}
	if got := paths(find(fileFindInput{Pattern: "dialog"})); got != "src/ui/LoginDialog.cs" {
		t.Errorf("plain text: %s", got)
	}
	if got := paths(find(fileFindInput{Pattern: "src/**/*.ts"})); got != "src/api/order.ts,src/api/user.ts" {
		t.Errorf("path glob (node_modules must be skipped): %s", got)
	}
	if got := paths(find(fileFindInput{Pattern: "*.ts", IncludeIgnored: true})); !strings.Contains(got, "node_modules/pkg/index.ts") {
		t.Errorf("include_ignored: %s", got)
	}
	if got := paths(find(fileFindInput{Pattern: "*.ts", Sort: "mtime"})); got != "src/api/order.ts,src/api/user.ts" {
		t.Errorf("mtime sort: %s", got)
	}
	if got := paths(find(fileFindInput{Pattern: "api", Type: "dir"})); got != "src/api" {
		t.Errorf("dir type: %s", got)
	}
	o := find(fileFindInput{Pattern: "*.cs", MaxResults: 1})
	if o.Returned != 1 || o.Total != 2 || o.NextOffset == nil || *o.NextOffset != 1 {
		t.Errorf("paging: %+v", o)
	}
	o = find(fileFindInput{Pattern: "MainWindw.cs"})
	if len(o.Entries) != 0 || len(o.Hints) == 0 || !strings.Contains(o.Hints[0], "MainWindow.cs") {
		t.Errorf("near-name hint: %+v", o)
	}
}
