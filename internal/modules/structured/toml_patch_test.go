package structured

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPatchTOMLSurgicalExact(t *testing.T) {
	cases := []struct {
		name   string
		src    string
		query  string
		value  any
		delete bool
		want   string
	}{
		{
			name:  "scalar keeps comments, order and quotes",
			src:   "# top\n[server]\nport = 8080 # inline\nhost = \"x\"\n",
			query: "server.port", value: int64(9090),
			want: "# top\n[server]\nport = 9090 # inline\nhost = \"x\"\n",
		},
		{
			name:  "literal string style kept",
			src:   "[paths]\nroot = 'C:\\data'\n",
			query: "paths.root", value: `D:\data`,
			want: "[paths]\nroot = 'D:\\data'\n",
		},
		{
			name:  "string needing escapes uses basic string",
			src:   "name = 'a'\n",
			query: "name", value: "it's",
			want: "name = \"it's\"\n",
		},
		{
			name:  "insert into table after last entry",
			src:   "[server]\nport = 1\n\n[db]\nurl = \"x\"\n",
			query: "server.host", value: "localhost",
			want: "[server]\nport = 1\nhost = \"localhost\"\n\n[db]\nurl = \"x\"\n",
		},
		{
			name:  "insert into empty table",
			src:   "[server]\n[db]\nurl = \"x\"\n",
			query: "server.port", value: int64(80),
			want: "[server]\nport = 80\n[db]\nurl = \"x\"\n",
		},
		{
			name:  "insert into root before first table",
			src:   "# config\n[server]\nport = 1\n",
			query: "title", value: "app",
			want: "# config\ntitle = \"app\"\n\n[server]\nport = 1\n",
		},
		{
			name:  "insert at end of file without newline",
			src:   "[server]\nport = 1",
			query: "server.debug", value: true,
			want: "[server]\nport = 1\ndebug = true\n",
		},
		{
			name:  "delete key line",
			src:   "[server]\nport = 1 # p\nhost = \"x\"\n",
			query: "server.port", delete: true,
			want: "[server]\nhost = \"x\"\n",
		},
		{
			name:  "array of tables element",
			src:   "[[bin]]\nname = \"a\"\n\n[[bin]]\nname = \"b\"\n",
			query: "bin[1].name", value: "c",
			want: "[[bin]]\nname = \"a\"\n\n[[bin]]\nname = \"c\"\n",
		},
		{
			name:  "scalar array value",
			src:   "[tool]\nargs = [\"a\"] # list\n",
			query: "tool.args", value: []any{"a", "b"},
			want: "[tool]\nargs = [\"a\", \"b\"] # list\n",
		},
		{
			name:  "dotted key entry",
			src:   "server.port = 1\n",
			query: "server.port", value: int64(2),
			want: "server.port = 2\n",
		},
		{
			name:  "multi-line array is replaced as a unit",
			src:   "deps = [\n  \"a\", # first\n  \"b\",\n]\nx = 1\n",
			query: "x", value: int64(2),
			want: "deps = [\n  \"a\", # first\n  \"b\",\n]\nx = 2\n",
		},
		{
			name:  "crlf preserved on insert",
			src:   "[a]\r\nb = 1\r\n",
			query: "a.c", value: int64(2),
			want: "[a]\r\nb = 1\r\nc = 2\r\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			toks := mustTokens(t, tc.query)
			got, err := patchTOMLSurgical([]byte(tc.src), toks, normalizeValue(tc.value), tc.delete)
			if err != nil {
				t.Fatalf("patch error: %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("mismatch\n--- got ---\n%s\n--- want ---\n%s", got, tc.want)
			}
			expected, _, err := expectedPatchedDoc([]byte(tc.src), "toml", toks, normalizeValue(tc.value), tc.delete)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := semanticallyEqual(got, "toml", expected); err != nil || !ok {
				t.Fatalf("semantic mismatch (err=%v)", err)
			}
		})
	}
}

func TestStructPatchTOMLHandlerFallbackWarns(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root)
	p := filepath.Join(root, "app.toml")
	orig := "# keep me\n[server]\nport = 8080 # inline\n"
	writeFile(t, p, []byte(orig))

	// Surgical path.
	res, _, _ := mod.handleStructPatch(context.Background(), nil, structPatchInput{Path: p, Query: "server.port", Value: float64(9090), DryRun: boolPtr(false)})
	out := decodeResult[structPatchOutput](t, res)
	if !out.Applied || out.Mode != "surgical" || len(out.Warnings) != 0 {
		t.Fatalf("unexpected surgical output: %+v", out)
	}
	data, _ := os.ReadFile(p)
	if string(data) != "# keep me\n[server]\nport = 9090 # inline\n" {
		t.Fatalf("unexpected content:\n%s", data)
	}

	// Setting a table value cannot be done in place: fallback + warning, dry run only.
	res, _, _ = mod.handleStructPatch(context.Background(), nil, structPatchInput{Path: p, Query: "server.tls", Value: map[string]any{"cert": "a.pem"}})
	out = decodeResult[structPatchOutput](t, res)
	if out.Mode != "rewrite" || len(out.Warnings) == 0 || !strings.Contains(out.Warnings[0], "formatting_changed") {
		t.Fatalf("expected rewrite warning: %+v", out)
	}
	if out.Applied {
		t.Fatal("dry run must not apply")
	}
}
