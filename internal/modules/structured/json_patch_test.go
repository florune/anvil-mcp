package structured

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustTokens(t *testing.T, q string) []pathToken {
	t.Helper()
	toks, err := parsePathExpr(q)
	if err != nil {
		t.Fatalf("parsePathExpr(%q): %v", q, err)
	}
	return toks
}

func TestPatchJSONSurgicalExact(t *testing.T) {
	cases := []struct {
		name   string
		src    string
		query  string
		value  any
		delete bool
		want   string
	}{
		{
			name:  "package.json version keeps order and formatting",
			src:   "{\n  \"name\": \"demo\",\n  \"version\": \"1.0.0\",\n  \"scripts\": {\"dev\": \"vite\"},\n  \"files\": [1,2]\n}\n",
			query: "version", value: "1.0.1",
			want: "{\n  \"name\": \"demo\",\n  \"version\": \"1.0.1\",\n  \"scripts\": {\"dev\": \"vite\"},\n  \"files\": [1,2]\n}\n",
		},
		{
			name:  "inline object member",
			src:   "{\n  \"b\": 1,\n  \"a\": {\"z\": 1, \"y\": 2}\n}\n",
			query: "a.y", value: int64(3),
			want: "{\n  \"b\": 1,\n  \"a\": {\"z\": 1, \"y\": 3}\n}\n",
		},
		{
			name:  "insert into multi-line object adds comma to previous",
			src:   "{\n  \"a\": 1,\n  \"b\": 2\n}\n",
			query: "c", value: true,
			want: "{\n  \"a\": 1,\n  \"b\": 2,\n  \"c\": true\n}\n",
		},
		{
			name:  "insert keeps line comment on its member",
			src:   "{\n  \"a\": 1, // first\n  \"b\": 2 // second\n}\n",
			query: "c", value: int64(3),
			want: "{\n  \"a\": 1, // first\n  \"b\": 2, // second\n  \"c\": 3\n}\n",
		},
		{
			name:  "insert follows trailing-comma style (JSONC)",
			src:   "{\n  // settings\n  \"a\": 1,\n}\n",
			query: "b", value: "x",
			want: "{\n  // settings\n  \"a\": 1,\n  \"b\": \"x\",\n}\n",
		},
		{
			name:  "insert into empty object",
			src:   "{\n  \"deps\": {}\n}\n",
			query: "deps.vue", value: "^3",
			want: "{\n  \"deps\": {\n    \"vue\": \"^3\"\n  }\n}\n",
		},
		{
			name:  "insert creates missing parents",
			src:   "{\n  \"a\": 1\n}\n",
			query: "x.y", value: int64(2),
			want: "{\n  \"a\": 1,\n  \"x\": {\n    \"y\": 2\n  }\n}\n",
		},
		{
			name:  "insert into single-line object",
			src:   "{\"a\": 1, \"b\": 2}\n",
			query: "c", value: int64(3),
			want: "{\"a\": 1, \"b\": 2, \"c\": 3}\n",
		},
		{
			name:  "insert into compact single-line object",
			src:   "{\"a\":1,\"b\":2}",
			query: "c", value: int64(3),
			want: "{\"a\":1,\"b\":2,\"c\":3}",
		},
		{
			name:  "delete middle member removes its line",
			src:   "{\n  \"a\": 1,\n  \"b\": 2,\n  \"c\": 3\n}\n",
			query: "b", delete: true,
			want: "{\n  \"a\": 1,\n  \"c\": 3\n}\n",
		},
		{
			name:  "delete last member removes previous comma",
			src:   "{\n  \"a\": 1,\n  \"b\": 2\n}\n",
			query: "b", delete: true,
			want: "{\n  \"a\": 1\n}\n",
		},
		{
			name:  "delete last member with trailing comma style",
			src:   "{\n  \"a\": 1,\n  \"b\": 2,\n}\n",
			query: "b", delete: true,
			want: "{\n  \"a\": 1,\n}\n",
		},
		{
			name:  "delete only member",
			src:   "{\n  \"a\": {\n    \"x\": 1\n  }\n}\n",
			query: "a.x", delete: true,
			want: "{\n  \"a\": {}\n}\n",
		},
		{
			name:  "delete in single-line array",
			src:   "{\"items\": [\"a\", \"b\", \"c\"]}\n",
			query: "items[1]", delete: true,
			want: "{\"items\": [\"a\", \"c\"]}\n",
		},
		{
			name:  "delete last in single-line array",
			src:   "{\"items\": [\"a\", \"b\", \"c\"]}\n",
			query: "items[2]", delete: true,
			want: "{\"items\": [\"a\", \"b\"]}\n",
		},
		{
			name:  "delete member with comment above keeps comment",
			src:   "{\n  \"a\": 1,\n  // about b\n  \"b\": 2,\n  \"c\": 3\n}\n",
			query: "b", delete: true,
			want: "{\n  \"a\": 1,\n  // about b\n  \"c\": 3\n}\n",
		},
		{
			name:  "set composite value uses file indentation",
			src:   "{\n    \"a\": 1\n}\n",
			query: "a", value: map[string]any{"k": []any{int64(1), int64(2)}},
			want: "{\n    \"a\": {\n        \"k\": [\n            1,\n            2\n        ]\n    }\n}\n",
		},
		{
			name:  "tab indentation detected",
			src:   "{\n\t\"a\": 1\n}\n",
			query: "b", value: map[string]any{"c": int64(1)},
			want: "{\n\t\"a\": 1,\n\t\"b\": {\n\t\t\"c\": 1\n\t}\n}\n",
		},
		{
			name:  "html characters and unicode are not escaped",
			src:   "{\"a\": \"x\"}",
			query: "a", value: "<b>&中文</b>",
			want: "{\"a\": \"<b>&中文</b>\"}",
		},
		{
			name:  "crlf preserved on insert",
			src:   "{\r\n  \"a\": 1\r\n}\r\n",
			query: "b", value: int64(2),
			want: "{\r\n  \"a\": 1,\r\n  \"b\": 2\r\n}\r\n",
		},
		{
			name:  "bom preserved",
			src:   "\xEF\xBB\xBF{\"a\": 1}",
			query: "a", value: int64(2),
			want: "\xEF\xBB\xBF{\"a\": 2}",
		},
		{
			name:  "block comment and nested array element",
			src:   "{\n  /* servers */\n  \"servers\": [\n    {\"port\": 80},\n    {\"port\": 81}\n  ]\n}\n",
			query: "servers[1].port", value: int64(8081),
			want: "{\n  /* servers */\n  \"servers\": [\n    {\"port\": 80},\n    {\"port\": 8081}\n  ]\n}\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			toks := mustTokens(t, tc.query)
			got, changed, err := patchJSONSurgical([]byte(tc.src), toks, normalizeValue(tc.value), tc.delete)
			if err != nil {
				t.Fatalf("patch error: %v", err)
			}
			if !changed {
				t.Fatalf("expected change")
			}
			if string(got) != tc.want {
				t.Fatalf("mismatch\n--- got ---\n%s\n--- want ---\n%s", got, tc.want)
			}
			expected, _, err := expectedPatchedDoc([]byte(tc.src), "json", toks, normalizeValue(tc.value), tc.delete)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := semanticallyEqual(got, "json", expected); err != nil || !ok {
				t.Fatalf("semantic mismatch (err=%v)", err)
			}
		})
	}
}

func TestPatchJSONSurgicalNoChangeAndErrors(t *testing.T) {
	src := []byte("{\n  \"a\": 1,\n  \"arr\": [1]\n}\n")
	if _, changed, err := patchJSONSurgical(src, mustTokens(t, "a"), int64(1), false); err != nil || changed {
		t.Fatalf("setting identical value should be a no-op: changed=%v err=%v", changed, err)
	}
	if _, changed, err := patchJSONSurgical(src, mustTokens(t, "missing"), nil, true); err != nil || changed {
		t.Fatalf("deleting missing key should be a no-op: changed=%v err=%v", changed, err)
	}
	for _, q := range []string{"arr[5]", "a.b", "arr.x", "items[*]"} {
		if _, _, err := patchJSONSurgical(src, mustTokens(t, q), int64(1), false); err == nil {
			t.Errorf("expected error for %q", q)
		}
	}
	if _, _, err := patchJSONSurgical([]byte("{\"a\": }"), mustTokens(t, "a"), int64(1), false); err == nil {
		t.Error("expected parse error for malformed JSON")
	}
}

// TestPatchJSONSurgicalExhaustive sets and deletes every path of several
// documents and checks the result against the decode/modify oracle.
func TestPatchJSONSurgicalExhaustive(t *testing.T) {
	docs := []string{
		"{\n  \"name\": \"demo\",\n  \"version\": \"1.0.0\",\n  \"scripts\": {\n    \"dev\": \"vite\",\n    \"build\": \"vite build\"\n  },\n  \"tags\": [\"a\", \"b\"],\n  \"nested\": {\"x\": [1, {\"y\": null}], \"z\": {}}\n}\n",
		"{\r\n\t// comment\r\n\t\"a\": [1, 2, 3,],\r\n\t\"b\": {\"c\": true, /* inline */ \"d\": false},\r\n}\r\n",
		"[{\"a\":1},{\"b\":[]},3]",
		"{\"k\":{\"k\":{\"k\":\"deep\"}}}",
	}
	values := []any{"str", int64(42), 1.5, true, nil, []any{int64(1), "two"}, map[string]any{"m": int64(1)}}

	for di, src := range docs {
		doc, err := parseStructured([]byte(src), "json")
		if err != nil {
			t.Fatalf("doc %d: %v", di, err)
		}
		for _, q := range collectPaths(doc, "") {
			toks := mustTokens(t, q)
			checks := []struct {
				val any
				del bool
			}{{del: true}}
			for _, v := range values {
				checks = append(checks, struct {
					val any
					del bool
				}{val: v})
			}
			for _, c := range checks {
				got, _, err := patchJSONSurgical([]byte(src), toks, normalizeValue(c.val), c.del)
				if err != nil {
					t.Fatalf("doc %d path %q del=%v: %v", di, q, c.del, err)
				}
				expected, _, err := expectedPatchedDoc([]byte(src), "json", toks, normalizeValue(c.val), c.del)
				if err != nil {
					t.Fatal(err)
				}
				if ok, err := semanticallyEqual(got, "json", expected); err != nil || !ok {
					t.Fatalf("doc %d path %q del=%v val=%v: semantic mismatch (err=%v)\n%s", di, q, c.del, c.val, err, got)
				}
			}
			// Insert a brand-new key under every object path.
			if _, isObj := mustEval(doc, toks).(map[string]any); isObj {
				nq := q + ".newKey"
				if q == "" {
					nq = "newKey"
				}
				nt := mustTokens(t, nq)
				got, _, err := patchJSONSurgical([]byte(src), nt, int64(7), false)
				if err != nil {
					t.Fatalf("doc %d insert %q: %v", di, nq, err)
				}
				expected, _, _ := expectedPatchedDoc([]byte(src), "json", nt, int64(7), false)
				if ok, err := semanticallyEqual(got, "json", expected); err != nil || !ok {
					t.Fatalf("doc %d insert %q: semantic mismatch (err=%v)\n%s", di, nq, err, got)
				}
			}
		}
	}
}

func diffLineCounts(diff string) (del, add int) {
	for _, l := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "---"), strings.HasPrefix(l, "+++"):
		case strings.HasPrefix(l, "-"):
			del++
		case strings.HasPrefix(l, "+"):
			add++
		}
	}
	return del, add
}

func mustEval(doc any, toks []pathToken) any {
	v, _ := evalQuery(doc, toks)
	return v
}

func collectPaths(node any, prefix string) []string {
	var out []string
	if prefix != "" {
		out = append(out, prefix)
	}
	switch x := node.(type) {
	case map[string]any:
		for k, v := range x {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			out = append(out, collectPaths(v, p)...)
		}
	case []any:
		for i, v := range x {
			out = append(out, collectPaths(v, fmt.Sprintf("%s[%d]", prefix, i))...)
		}
	}
	return out
}

func TestStructPatchJSONHandlerMinimalDiffAndJSONC(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root)

	pkg := filepath.Join(root, "package.json")
	orig := "{\n  \"name\": \"demo\",\n  \"version\": \"1.0.0\",\n  \"dependencies\": {\"vue\": \"^3.4.0\", \"axios\": \"^1.6.0\"}\n}\n"
	writeFile(t, pkg, []byte(orig))
	res, _, _ := mod.handleStructPatch(context.Background(), nil, structPatchInput{Path: pkg, Query: "dependencies.vue", Value: "^3.5.0", DryRun: boolPtr(false)})
	out := decodeResult[structPatchOutput](t, res)
	if !out.Applied || out.Mode != "surgical" {
		t.Fatalf("unexpected output: %+v", out)
	}
	if del, add := diffLineCounts(out.Diff); del != 1 || add != 1 {
		t.Fatalf("diff should touch exactly one line:\n%s", out.Diff)
	}
	data, _ := os.ReadFile(pkg)
	if string(data) != strings.Replace(orig, "^3.4.0", "^3.5.0", 1) {
		t.Fatalf("unexpected file content:\n%s", data)
	}

	tsconfig := filepath.Join(root, "tsconfig.json")
	tsOrig := "{\n  // compiler settings\n  \"compilerOptions\": {\n    \"strict\": true, // keep strict\n    \"target\": \"ES2020\",\n  },\n}\n"
	writeFile(t, tsconfig, []byte(tsOrig))
	q, _, _ := mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: tsconfig, Query: "compilerOptions.target"})
	if qo := decodeResult[structQueryOutput](t, q); !qo.Found || qo.Value != "ES2020" {
		t.Fatalf("JSONC query failed: %+v", qo)
	}
	res, _, _ = mod.handleStructPatch(context.Background(), nil, structPatchInput{Path: tsconfig, Query: "compilerOptions.target", Value: "ES2022", DryRun: boolPtr(false)})
	if out := decodeResult[structPatchOutput](t, res); !out.Applied {
		t.Fatalf("JSONC patch failed: %+v", out)
	}
	data, _ = os.ReadFile(tsconfig)
	if string(data) != strings.Replace(tsOrig, "ES2020", "ES2022", 1) {
		t.Fatalf("JSONC comments not preserved:\n%s", data)
	}

	jsonc := filepath.Join(root, "settings.jsonc")
	writeFile(t, jsonc, []byte("{ /* c */ \"a\": 1 }"))
	q, _, _ = mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: jsonc, Query: "a"})
	if qo := decodeResult[structQueryOutput](t, q); !qo.Found {
		t.Fatalf(".jsonc extension not detected: %+v", qo)
	}

	// Deleting a missing key is a no-op with a hint.
	res, _, _ = mod.handleStructPatch(context.Background(), nil, structPatchInput{Path: pkg, Query: "nope", Delete: true})
	if out := decodeResult[structPatchOutput](t, res); out.Changed || len(out.Hints) == 0 {
		t.Fatalf("expected no-op with hint: %+v", out)
	}
}
