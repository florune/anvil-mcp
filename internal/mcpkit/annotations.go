package mcpkit

import "github.com/modelcontextprotocol/go-sdk/mcp"

// BoolPtr returns a pointer to v for optional MCP annotation hint fields.
func BoolPtr(v bool) *bool { return &v }

// ReadOnlyAnnotations marks a strictly read-only, closed-world local tool
// so MCP clients (such as Codex, Claude Code, and Cursor) can safely auto-approve it.
func ReadOnlyAnnotations(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    true,
		DestructiveHint: BoolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   BoolPtr(false),
	}
}

// LocalWriteAnnotations marks a local workspace tool that may write files
// (with built-in dry_run preview and pathguard confinement).
func LocalWriteAnnotations(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: BoolPtr(false),
		IdempotentHint:  false,
		OpenWorldHint:   BoolPtr(false),
	}
}

// NetworkAnnotations marks a tool that performs outbound HTTP requests.
func NetworkAnnotations(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: BoolPtr(false),
		IdempotentHint:  false,
		OpenWorldHint:   BoolPtr(true),
	}
}
