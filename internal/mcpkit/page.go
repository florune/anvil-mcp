package mcpkit

import (
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Page is the shared pagination/truncation block for list-style results.
// Tools embed it so every list answers the same questions: how many exist,
// how many were returned, and how to get the rest.
type Page struct {
	Total      int  `json:"total"`
	Returned   int  `json:"returned"`
	Truncated  bool `json:"truncated,omitempty"`
	NextOffset *int `json:"next_offset,omitempty" jsonschema:"Pass as offset to fetch the next page"`
}

// NewPage builds a Page for items [offset, offset+returned) out of total.
func NewPage(total, offset, returned int) Page {
	p := Page{Total: total, Returned: returned}
	if next := offset + returned; next < total {
		p.Truncated = true
		p.NextOffset = &next
	}
	return p
}

// ErrorWithHints returns a tool error whose text states the problem first and
// then concrete next steps, so a model can correct its next call.
func ErrorWithHints(msg string, hints ...string) *mcp.CallToolResult {
	var b strings.Builder
	b.WriteString(msg)
	for _, h := range hints {
		if strings.TrimSpace(h) == "" {
			continue
		}
		b.WriteString("\nhint: ")
		b.WriteString(h)
	}
	return Error("%s", b.String())
}

// Hintf is a small helper for building hint strings.
func Hintf(format string, args ...any) string { return fmt.Sprintf(format, args...) }
