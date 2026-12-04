package mcpkit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// DefaultMaxOutputBytes is used when a caller passes a non-positive maxBytes limit.
const DefaultMaxOutputBytes = 49152

// PrettyJSONLimit is the largest JSON payload that is returned indented.
const PrettyJSONLimit = 8192

const truncNoticeShortFmt = "\n\n[truncated: returned %d of %d bytes]"

const truncNoticeFmt = "\n\n[truncated: returned %d of %d bytes; narrow the request (path, glob, query, line range) or use limit/offset to page]"

// Text constructs a text CallToolResult, applying UTF-8 safe truncation with a clear
// truncation notice whenever the payload exceeds maxBytes.
func Text(s string, maxBytes int) *mcp.CallToolResult {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxOutputBytes
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: truncateWithNotice(s, maxBytes)},
		},
	}
}

// JSON serializes v as JSON into a CallToolResult. It prefers indented JSON when it fits
// within maxBytes, falls back to compact JSON to avoid unnecessary truncation, and finally
// applies UTF-8 safe truncation with a clear notice if it still exceeds maxBytes.
func JSON(v any, maxBytes int) *mcp.CallToolResult {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxOutputBytes
	}

	pretty, err := marshalJSON(v, true)
	if err != nil {
		return Error("marshal json response: %v", err)
	}
	// Indentation helps readability for small payloads but costs tokens on
	// large ones, so only small results are pretty-printed.
	if len(pretty) <= maxBytes && len(pretty) <= PrettyJSONLimit {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: pretty},
			},
		}
	}

	compact, err := marshalJSON(v, false)
	if err != nil {
		return Error("marshal compact json response: %v", err)
	}
	return Text(compact, maxBytes)
}

// Error constructs a tool-level error CallToolResult (IsError: true) so the LLM can read
// the failure reason and self-correct.
func Error(format string, args ...any) *mcp.CallToolResult {
	msg := fmt.Sprintf(format, args...)
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: truncateWithNotice(msg, DefaultMaxOutputBytes)},
		},
		IsError: true,
	}
}

// TruncateEllipsis trims s to at most maxBytes bytes without splitting multi-byte
// UTF-8 runes, appending "..." when truncation occurs.
func TruncateEllipsis(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 3 {
		return truncateUTF8(s, maxBytes)
	}
	return truncateUTF8(s, maxBytes-3) + "..."
}

func marshalJSON(v any, indent bool) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func truncateWithNotice(s string, maxBytes int) string {
	total := len(s)
	if total <= maxBytes {
		return s
	}

	// Reserve space for the truncation notice so total output stays within maxBytes
	// whenever maxBytes is large enough to fit the notice plus content.
	// Use the guidance-rich notice when it costs at most a quarter of the
	// budget; fall back to the short form for tiny limits.
	noticeFmt := truncNoticeFmt
	if len(fmt.Sprintf(noticeFmt, maxBytes, total))*4 > maxBytes {
		noticeFmt = truncNoticeShortFmt
	}
	budget := maxBytes - len(fmt.Sprintf(noticeFmt, maxBytes, total))
	if budget <= 0 {
		budget = maxBytes
	}

	prefix := truncateUTF8(s, budget)
	notice := fmt.Sprintf(noticeFmt, len(prefix), total)
	return prefix + notice
}

func truncateUTF8(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	end := limit
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}
