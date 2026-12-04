package mcpkit

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestNewPage(t *testing.T) {
	p := NewPage(10, 0, 4)
	if !p.Truncated || p.NextOffset == nil || *p.NextOffset != 4 {
		t.Fatalf("unexpected page: %+v", p)
	}
	p = NewPage(10, 6, 4)
	if p.Truncated || p.NextOffset != nil {
		t.Fatalf("last page should not be truncated: %+v", p)
	}
}

func TestErrorWithHints(t *testing.T) {
	res := ErrorWithHints("key not found", "available keys: a, b", "")
	if !res.IsError {
		t.Fatal("expected error")
	}
	txt := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(txt, "key not found\nhint: available keys: a, b") || strings.Count(txt, "hint:") != 1 {
		t.Fatalf("unexpected text: %q", txt)
	}
}
