package structured

import (
	"strings"
	"testing"
)

func TestPatchYAMLSurgicalScalarPreservesOrderQuotesCommentsBlankLines(t *testing.T) {
	orig := `# Global config
app:
  name: "settlement-api" # keep quote and comment
  env: "staging"

payment_gateway:
  primary:
    provider: "stripe-mock"
    timeout_seconds: 12
    max_retries: 3 # retry cap
    backoff_ms: 500
  fallback:
    max_retries: 2

alerts:
  enabled: true
`
	tokens, err := parsePathExpr("payment_gateway.primary.max_retries")
	if err != nil {
		t.Fatal(err)
	}
	patched, err := patchYAML([]byte(orig), tokens, int64(5), false)
	if err != nil {
		t.Fatalf("patchYAML: %v", err)
	}
	got := string(patched)
	diff := buildUnifiedDiff("app_config.yaml", orig, got)

	// Must change ONLY the single max_retries line, preserving comments, quotes, blank lines, and order!
	if !strings.Contains(diff, "-    max_retries: 3 # retry cap") || !strings.Contains(diff, "+    max_retries: 5 # retry cap") {
		t.Fatalf("expected 1-line surgical diff preserving inline comment, got:\n%s", diff)
	}
	if strings.Contains(diff, "+alerts:") || strings.Contains(diff, "-  name:") {
		t.Fatalf("diff unexpectedly reordered keys or stripped quotes:\n%s", diff)
	}
	// Must preserve blank lines too (only 1 '-' line and 1 '+' line in hunk, besides ---/+++ headers).
	minusLines, plusLines := 0, 0
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---") {
			minusLines++
		}
		if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
			plusLines++
		}
	}
	if minusLines != 1 || plusLines != 1 {
		t.Fatalf("expected strictly 1-line surgical diff (no blank lines dropped), got -%d/+%d:\n%s", minusLines, plusLines, diff)
	}

	// Test updating a quoted string preserves quotes and inline comment.
	tokens2, _ := parsePathExpr("app.name")
	patched2, err := patchYAML([]byte(orig), tokens2, "billing-api", false)
	if err != nil {
		t.Fatalf("patchYAML quoted string: %v", err)
	}
	if !strings.Contains(string(patched2), `name: "billing-api" # keep quote and comment`) {
		t.Fatalf("expected preserved quotes and inline comment, got:\n%s", string(patched2))
	}
}

func TestPatchYAMLNodePreservesOrderAndCommentsOnInsertAndDelete(t *testing.T) {
	orig := `# Header comment
z_first:
  keep: "quoted"
a_second:
  remove_me: 1
  stay: 2
`
	// Insert new key into z_first -> should NOT sort a_second before z_first!
	tokensIns, _ := parsePathExpr("z_first.added")
	patchedIns, err := patchYAML([]byte(orig), tokensIns, "hello", false)
	if err != nil {
		t.Fatalf("patchYAML insert: %v", err)
	}
	outIns := string(patchedIns)
	if strings.Index(outIns, "z_first:") > strings.Index(outIns, "a_second:") {
		t.Fatalf("key order was broken on insert:\n%s", outIns)
	}
	if !strings.Contains(outIns, "# Header comment") || !strings.Contains(outIns, `"quoted"`) {
		t.Fatalf("header comment or quote lost on insert:\n%s", outIns)
	}

	// Delete a_second.remove_me -> keeps order and comments!
	tokensDel, _ := parsePathExpr("a_second.remove_me")
	patchedDel, err := patchYAML([]byte(orig), tokensDel, nil, true)
	if err != nil {
		t.Fatalf("patchYAML delete: %v", err)
	}
	outDel := string(patchedDel)
	if strings.Contains(outDel, "remove_me") {
		t.Fatalf("expected remove_me deleted:\n%s", outDel)
	}
	if strings.Index(outDel, "z_first:") > strings.Index(outDel, "a_second:") {
		t.Fatalf("key order was broken on delete:\n%s", outDel)
	}
}
