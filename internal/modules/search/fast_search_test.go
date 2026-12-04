package search

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
)

type flatHit struct {
	File string
	lineHit
}

func flatHits(out fastSearchOutput) []flatHit {
	var res []flatHit
	for _, f := range out.Files {
		for _, h := range f.Hits {
			res = append(res, flatHit{f.File, h})
		}
	}
	return res
}

func hintsContain(out fastSearchOutput, want string) bool {
	for _, h := range out.Hints {
		if strings.Contains(h, want) {
			return true
		}
	}
	return false
}

func TestFastSearchFeatures(t *testing.T) {
	root := t.TempDir()

	longUnicode := "needle " + strings.Repeat("中文日志内容🔥", 40)
	writeFile(t, filepath.Join(root, "a.go"), []byte("line1\nline2\nNeedle here\nline4\nline5\n"))
	writeFile(t, filepath.Join(root, "b.ts"), []byte("const x = 1\nconst y = 'NEEDLE_123'\n"+longUnicode+"\n"))
	writeFile(t, filepath.Join(root, "c.vue"), []byte("<script>\nconst needle = true\n</script>\n"))
	writeFile(t, filepath.Join(root, "node_modules", "ignored.ts"), []byte("needle inside node_modules\n"))
	writeFile(t, filepath.Join(root, ".git", "config"), []byte("needle inside git\n"))
	writeFile(t, filepath.Join(root, "bin.dat"), []byte("needle\x00\x01\x02"))

	mod := newTestModule(t, root)
	search := func(in fastSearchInput) fastSearchOutput {
		t.Helper()
		if in.Path == "" {
			in.Path = root
		}
		res, _, _ := mod.handleFastSearch(context.Background(), nil, in)
		return decodeResult[fastSearchOutput](t, res)
	}

	// 1. Default case-insensitive literal search with default context_lines (2), grouped by file.
	out := search(fastSearchInput{Query: "needle"})
	if out.FilesScanned != 3 || out.MatchedFiles != 3 || out.TotalHits != 4 || out.Truncated || len(out.Files) != 3 {
		t.Fatalf("unexpected default search stats: %+v", out)
	}
	hits := flatHits(out)
	if hits[0].File != "a.go" || hits[0].Line != 3 || len(hits[0].Before) != 2 || len(hits[0].After) != 2 {
		t.Errorf("unexpected hit[0] context: %+v", hits[0])
	}
	longHit := hits[2]
	if longHit.File != "b.ts" || longHit.Line != 3 {
		t.Fatalf("expected longHit at b.ts:3, got %+v", longHit)
	}
	if !utf8.ValidString(longHit.Text) || len(longHit.Text) > maxSearchLineBytes || !strings.HasSuffix(longHit.Text, "...") {
		t.Errorf("long UTF-8 line truncation invalid: len=%d valid=%v", len(longHit.Text), utf8.ValidString(longHit.Text))
	}

	// 2. Explicit context_lines: 0 returns no Before/After.
	out = search(fastSearchInput{Query: "Needle", CaseSensitive: true, ContextLines: intPtr(0)})
	hits = flatHits(out)
	if len(hits) != 1 || hits[0].File != "a.go" || len(hits[0].Before) != 0 || len(hits[0].After) != 0 {
		t.Errorf("case_sensitive + context_lines=0 unexpected: %+v", out)
	}

	// 3. Comma-separated glob + regex + max_hits truncation.
	out = search(fastSearchInput{Query: `needle(_\d+)?`, Regex: true, Glob: "*.ts, *.vue", MaxHits: 2})
	if out.FilesScanned != 2 || out.TotalHits != 3 || len(flatHits(out)) != 2 || !out.Truncated || len(out.Hints) == 0 {
		t.Errorf("glob+regex+max_hits unexpected: %+v", out)
	}

	// 4. Output modes and multiple queries.
	out = search(fastSearchInput{Queries: []string{"line4", "const x"}, Output: "files"})
	if len(out.Files) != 2 || out.Files[0].File != "a.go" || out.Files[1].File != "b.ts" || len(out.Files[0].Hits) != 0 {
		t.Errorf("files mode with queries: %+v", out)
	}
	out = search(fastSearchInput{Query: "needle", Output: "count"})
	if len(out.Files) != 3 || out.Files[1].Count != 2 {
		t.Errorf("count mode: %+v", out)
	}
	out = search(fastSearchInput{Queries: []string{"line4", "line5"}, ContextLines: intPtr(0)})
	hits = flatHits(out)
	if len(hits) != 2 || hits[0].Query != "line4" || hits[1].Query != "line5" {
		t.Errorf("per-hit query labels: %+v", hits)
	}

	// 5. Exclude, ** globs and include_ignored.
	out = search(fastSearchInput{Query: "needle", Exclude: "*.ts,*.vue"})
	if out.MatchedFiles != 1 || out.Files[0].File != "a.go" {
		t.Errorf("exclude: %+v", out)
	}
	out = search(fastSearchInput{Query: "needle", Glob: "**/*.ts", IncludeIgnored: true, Output: "files"})
	if len(out.Files) != 2 || out.Files[1].File != "node_modules/ignored.ts" {
		t.Errorf("** glob + include_ignored: %+v", out)
	}
}

func TestFastSearchGBKAndDiagnostics(t *testing.T) {
	root := t.TempDir()
	gbk, _ := simplifiedchinese.GBK.NewEncoder().Bytes([]byte("// 登录失败(重试)\r\nint retry = 3;\r\n"))
	writeFile(t, filepath.Join(root, "legacy.cs"), gbk)
	writeFile(t, filepath.Join(root, "svc.go"), []byte("func (g *Guard) Resolve() {}\nvar Total = 1\n"))
	mod := newTestModule(t, root)
	search := func(in fastSearchInput) fastSearchOutput {
		t.Helper()
		in.Path = root
		res, _, _ := mod.handleFastSearch(context.Background(), nil, in)
		return decodeResult[fastSearchOutput](t, res)
	}

	if out := search(fastSearchInput{Query: "登录失败"}); out.TotalHits != 1 || out.Files[0].File != "legacy.cs" {
		t.Fatalf("GBK file must be searchable with Chinese text: %+v", out)
	}

	// Unescaped regex metacharacters.
	out := search(fastSearchInput{Query: "func (g *Guard)", Regex: true})
	if out.TotalHits != 0 || !hintsContain(out, "searched literally (regex: false) matches 1") {
		t.Errorf("regex escape hint missing: %+v", out.Hints)
	}
	// Regex-looking literal.
	out = search(fastSearchInput{Query: `retry = \d+`})
	if !hintsContain(out, "with regex: true it matches 1") {
		t.Errorf("regex-looking hint missing: %+v", out.Hints)
	}
	// Case.
	out = search(fastSearchInput{Query: "total", CaseSensitive: true})
	if !hintsContain(out, "ignoring case finds 1") {
		t.Errorf("case hint missing: %+v", out.Hints)
	}
	// Glob filtered everything.
	out = search(fastSearchInput{Query: "retry", Glob: "*.go"})
	if !hintsContain(out, "without them there are 1 match(es), e.g. in legacy.cs") {
		t.Errorf("glob hint missing: %+v", out.Hints)
	}
}
