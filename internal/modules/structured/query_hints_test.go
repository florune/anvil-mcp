package structured

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestStructQueryMissHints(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root)
	p := filepath.Join(root, "config.yaml")
	writeFile(t, p, []byte("security:\n  allowed_roots: [a, b]\n  max_output_bytes: 1\nservers:\n  - name: x\n"))

	q := func(query string) structQueryOutput {
		res, _, _ := mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: p, Query: query})
		return decodeResult[structQueryOutput](t, res)
	}

	out := q("security.allowed_root")
	if out.Found || out.Miss == nil || out.Miss.DidYouMean != "allowed_roots" || out.Miss.FoundPrefix != "security" ||
		strings.Join(out.Miss.Available, ",") != "allowed_roots,max_output_bytes" {
		t.Fatalf("typo hint: %+v", out.Miss)
	}
	out = q("Security.max_output_bytes")
	if out.Miss == nil || out.Miss.DidYouMean != "security" || out.Miss.FoundPrefix != "" {
		t.Fatalf("case hint: %+v", out.Miss)
	}
	out = q("servers[3].name")
	if out.Miss == nil || !strings.Contains(out.Miss.Note, "1 element") {
		t.Fatalf("index hint: %+v", out.Miss)
	}
	out = q("security.max_output_bytes.x")
	if out.Miss == nil || !strings.Contains(out.Miss.Note, "not an object") {
		t.Fatalf("type hint: %+v", out.Miss)
	}
	if out := q("security.allowed_roots"); !out.Found || out.Miss != nil {
		t.Fatalf("found query must not carry a miss: %+v", out)
	}
}
