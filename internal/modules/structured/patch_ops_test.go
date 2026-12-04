package structured

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStructPatchOpsAppendAndEnv(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root)
	apply := func(in structPatchInput) structPatchOutput {
		t.Helper()
		in.DryRun = boolPtr(false)
		res, _, _ := mod.handleStructPatch(context.Background(), nil, in)
		return decodeResult[structPatchOutput](t, res)
	}

	// JSON: several ops in one call, surgical append into an existing array.
	pkg := filepath.Join(root, "package.json")
	writeFile(t, pkg, []byte("{\n  \"name\": \"web\",\n  \"files\": [\n    \"dist\"\n  ],\n  \"scripts\": {\"dev\": \"vite\"}\n}\n"))
	out := apply(structPatchInput{Path: pkg, Ops: []patchOp{
		{Op: "set", Path: "version", Value: "1.0.0"},
		{Op: "append", Path: "files", Value: "README.md"},
		{Op: "set", Path: "scripts.build", Value: "vite build"},
		{Op: "append", Path: "keywords", Value: "mcp"},
	}})
	if !out.Applied || out.Mode != "surgical" {
		t.Fatalf("json ops: %+v", out)
	}
	got, _ := os.ReadFile(pkg)
	want := "{\n  \"name\": \"web\",\n  \"files\": [\n    \"dist\",\n    \"README.md\"\n  ],\n  \"scripts\": {\"dev\": \"vite\", \"build\": \"vite build\"},\n  \"version\": \"1.0.0\",\n  \"keywords\": [\n    \"mcp\"\n  ]\n}\n"
	if string(got) != want {
		t.Fatalf("json ops result:\n%s\nwant:\n%s", got, want)
	}

	// All-or-nothing: a failing op leaves the file untouched.
	res, _, _ := mod.handleStructPatch(context.Background(), nil, structPatchInput{Path: pkg, DryRun: boolPtr(false), Ops: []patchOp{
		{Op: "set", Path: "version", Value: "2.0.0"},
		{Op: "append", Path: "name", Value: "x"},
	}})
	if !res.IsError || !strings.Contains(resultText(t, res), "op 2 (append name)") || !strings.Contains(resultText(t, res), "not an array") {
		t.Fatalf("expected op 2 failure: %s", resultText(t, res))
	}
	if after, _ := os.ReadFile(pkg); string(after) != want {
		t.Fatal("failed ops must not write anything")
	}

	// YAML and TOML append.
	y := filepath.Join(root, "ci.yaml")
	writeFile(t, y, []byte("# pipeline\nsteps:\n  - build\n"))
	apply(structPatchInput{Path: y, Ops: []patchOp{{Op: "append", Path: "steps", Value: "test"}}})
	q, _, _ := mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: y, Query: "steps"})
	if arr := decodeResult[structQueryOutput](t, q).Value.([]any); len(arr) != 2 || arr[1] != "test" {
		t.Fatalf("yaml append: %v", arr)
	}
	tm := filepath.Join(root, "tool.toml")
	writeFile(t, tm, []byte("# tool\n[tool]\nargs = [\"a\"] # list\n"))
	out = apply(structPatchInput{Path: tm, Ops: []patchOp{{Op: "append", Path: "tool.args", Value: "b"}}})
	if b, _ := os.ReadFile(tm); string(b) != "# tool\n[tool]\nargs = [\"a\", \"b\"] # list\n" || out.Mode != "surgical" {
		t.Fatalf("toml append: %q %+v", b, out)
	}

	// .env: update keeps quotes/export/comments and CRLF; new keys are appended; delete removes the line.
	env := filepath.Join(root, ".env")
	writeFile(t, env, []byte("# db\r\nexport DB_HOST=localhost\r\nDB_PASS='old'\r\nPORT=8080 # web\r\n"))
	apply(structPatchInput{Path: env, Ops: []patchOp{
		{Op: "set", Path: "DB_HOST", Value: "10.0.0.5"},
		{Op: "set", Path: "DB_PASS", Value: "n3w pass"},
		{Op: "set", Path: "API_KEY", Value: "a#b"},
		{Op: "delete", Path: "PORT"},
	}})
	b, _ := os.ReadFile(env)
	wantEnv := "# db\r\nexport DB_HOST=10.0.0.5\r\nDB_PASS='n3w pass'\r\nAPI_KEY=\"a#b\"\r\n"
	if string(b) != wantEnv {
		t.Fatalf(".env result:\n%q\nwant:\n%q", b, wantEnv)
	}
	out = apply(structPatchInput{Path: env, Query: "MISSING", Delete: true})
	if out.Changed || len(out.Hints) == 0 || !strings.Contains(out.Hints[0], "nothing deleted") {
		t.Fatalf(".env delete missing: %+v", out)
	}
}
