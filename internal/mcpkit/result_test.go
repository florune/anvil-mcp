package mcpkit

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func extractText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil {
		t.Fatal("CallToolResult is nil")
	}
	if len(res.Content) != 1 {
		t.Fatalf("len(Content) = %d, want 1", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("Content[0] type = %T, want *mcp.TextContent", res.Content[0])
	}
	return tc.Text
}

func TestTextNoTruncation(t *testing.T) {
	res := Text("hello world", 100)
	if res.IsError {
		t.Error("IsError should be false")
	}
	if got := extractText(t, res); got != "hello world" {
		t.Errorf("got %q, want %q", got, "hello world")
	}
}

func TestTextTruncationWithinBudget(t *testing.T) {
	input := strings.Repeat("a", 500)
	res := Text(input, 120)
	got := extractText(t, res)

	if len(got) > 120 {
		t.Errorf("truncated output len = %d, want <= 120", len(got))
	}
	if !strings.Contains(got, "\n\n[truncated: returned ") || !strings.HasSuffix(got, " of 500 bytes]") {
		t.Errorf("missing expected truncation notice in %q", got)
	}
}

func TestTextUTF8SafeTruncation(t *testing.T) {
	// 3-byte Chinese characters and 4-byte emoji.
	input := "你好世界🔥测试文本🚀结束"

	for limit := 1; limit <= len(input)+5; limit++ {
		res := Text(input, limit)
		got := extractText(t, res)
		if !utf8.ValidString(got) {
			t.Fatalf("limit=%d produced invalid UTF-8: %q", limit, got)
		}
		if limit < len(input) {
			if !strings.Contains(got, "\n\n[truncated: returned ") {
				t.Fatalf("limit=%d missing truncation notice: %q", limit, got)
			}
		} else {
			if got != input {
				t.Fatalf("limit=%d should not truncate: got %q, want %q", limit, got, input)
			}
		}
	}
}

func TestTextDefaultMaxBytesWhenNonPositive(t *testing.T) {
	input := strings.Repeat("x", DefaultMaxOutputBytes+1000)
	res := Text(input, 0)
	got := extractText(t, res)
	if len(got) > DefaultMaxOutputBytes {
		t.Errorf("len = %d, want <= %d", len(got), DefaultMaxOutputBytes)
	}
	if !strings.Contains(got, "[truncated:") {
		t.Error("expected truncation notice when exceeding default max bytes")
	}
}

func TestJSONPrettyCompactAndTruncated(t *testing.T) {
	payload := map[string]any{
		"name":  "anvil-mcp",
		"url":   "https://example.com?a=1&b=2",
		"items": []string{"alpha", "beta", "gamma"},
	}

	// Fits pretty JSON; also verifies HTML characters like '&' are not escaped.
	res := JSON(payload, 4096)
	if res.IsError {
		t.Fatal("unexpected IsError")
	}
	pretty := extractText(t, res)
	if !strings.Contains(pretty, "\n  ") {
		t.Errorf("expected pretty-printed JSON, got %q", pretty)
	}
	if !strings.Contains(pretty, "a=1&b=2") {
		t.Errorf("expected unescaped '&' in JSON, got %q", pretty)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(pretty), &decoded); err != nil {
		t.Fatalf("pretty output is not valid JSON: %v", err)
	}

	// Tight limit where pretty fails but compact fits cleanly without truncation.
	compactRaw, err := marshalJSON(payload, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(compactRaw) >= len(pretty) {
		t.Fatalf("expected compact len (%d) < pretty len (%d)", len(compactRaw), len(pretty))
	}
	resCompact := JSON(payload, len(compactRaw))
	gotCompact := extractText(t, resCompact)
	if strings.Contains(gotCompact, "[truncated:") {
		t.Errorf("expected compact fallback without truncation, got %q", gotCompact)
	}
	if gotCompact != compactRaw {
		t.Errorf("got %q, want %q", gotCompact, compactRaw)
	}

	// Even tighter limit triggers UTF-8 safe truncation.
	bigPayload := map[string]string{"text": strings.Repeat("中", 200)}
	resTrunc := JSON(bigPayload, 100)
	gotTrunc := extractText(t, resTrunc)
	if !utf8.ValidString(gotTrunc) {
		t.Fatal("truncated JSON is not valid UTF-8")
	}
	if len(gotTrunc) > 100 {
		t.Errorf("truncated JSON len = %d, want <= 100", len(gotTrunc))
	}
	if !strings.Contains(gotTrunc, "\n\n[truncated: returned ") {
		t.Errorf("missing truncation notice: %q", gotTrunc)
	}
}

func TestJSONMarshalError(t *testing.T) {
	res := JSON(make(chan int), 1024)
	if !res.IsError {
		t.Error("expected IsError=true when JSON marshaling fails")
	}
	got := extractText(t, res)
	if !strings.Contains(got, "marshal json") {
		t.Errorf("unexpected error text: %q", got)
	}
}

func TestErrorHelper(t *testing.T) {
	res := Error("failed to open %q: code %d", "foo.txt", 42)
	if !res.IsError {
		t.Fatal("expected IsError=true")
	}
	got := extractText(t, res)
	want := `failed to open "foo.txt": code 42`
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestTruncateEllipsisUTF8Safe(t *testing.T) {
	input := "中文签名测试🔥Hello世界🚀末尾"

	if got := TruncateEllipsis(input, 0); got != "" {
		t.Errorf("maxBytes=0 got %q, want empty", got)
	}
	if got := TruncateEllipsis(input, len(input)); got != input {
		t.Errorf("exact length should not truncate: got %q", got)
	}

	for limit := 1; limit <= len(input)+3; limit++ {
		got := TruncateEllipsis(input, limit)
		if !utf8.ValidString(got) {
			t.Fatalf("limit=%d produced invalid UTF-8: %q", limit, got)
		}
		if len(got) > limit {
			t.Fatalf("limit=%d len(got)=%d exceeds limit: %q", limit, len(got), got)
		}
		if limit >= 4 && limit < len(input) && !strings.HasSuffix(got, "...") {
			t.Fatalf("limit=%d expected '...' suffix, got %q", limit, got)
		}
	}
}
