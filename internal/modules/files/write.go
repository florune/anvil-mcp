package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/florune/anvil-mcp/internal/fsutil"
	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/textdiff"
	"github.com/florune/anvil-mcp/internal/textenc"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fileWriteInput struct {
	Path      string `json:"path" jsonschema:"File to create or overwrite: absolute path, or relative to the workspace root. Parent directories are created"`
	Content   string `json:"content" jsonschema:"Full file content"`
	Overwrite bool   `json:"overwrite,omitempty" jsonschema:"Required to replace an existing file (protects against accidental overwrites)"`
	Encoding  string `json:"encoding,omitempty" jsonschema:"utf-8 (default for new files), utf-8-bom, utf-16le, gbk. Existing files keep their encoding unless this is set"`
	EOL       string `json:"eol,omitempty" jsonschema:"Line endings: lf, crlf or auto (default: keep the existing file's style; new files follow sibling files, else lf)"`
}

type fileWriteOutput struct {
	File     string   `json:"file"`
	Created  bool     `json:"created"`
	Bytes    int      `json:"bytes"`
	Lines    int      `json:"lines"`
	Encoding string   `json:"encoding"`
	SHA      string   `json:"sha"`
	Warnings []string `json:"warnings,omitempty"`
	Diff     string   `json:"diff,omitempty"`
}

func (m *Module) registerFileWrite(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "file_write",
		Description: "Use instead of Set-Content/Out-File/New-Item/echo > for creating files or replacing a whole file. " +
			"Writes atomically, creates parent directories, and controls encoding/BOM/line endings explicitly (defaults: new files UTF-8 without BOM; " +
			"existing files keep their encoding and line endings). Overwriting an existing file requires overwrite: true. " +
			"For small changes to an existing file prefer file_edit. Example: {path: \"docs/notes.md\", content: \"# Notes\\n\"}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Write File",
			ReadOnlyHint:    false,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  false,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleFileWrite)
}

func (m *Module) handleFileWrite(_ context.Context, _ *mcp.CallToolRequest, in fileWriteInput) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(in.Path) == "" {
		return mcpkit.ErrorWithHints("path is required"), nil, nil
	}
	target, err := m.guard.ResolveForWrite(in.Path)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}
	if int64(len(in.Content)) > m.maxFileBytes() {
		return mcpkit.ErrorWithHints(fmt.Sprintf("content is %d bytes, larger than max_file_bytes (%d)", len(in.Content), m.maxFileBytes())), nil, nil
	}

	var existing []byte
	var existingInfo textenc.Info
	perm := os.FileMode(0o644)
	st, statErr := os.Stat(target)
	switch {
	case statErr == nil && st.IsDir():
		return mcpkit.ErrorWithHints(fmt.Sprintf("%s is a directory", target)), nil, nil
	case statErr == nil:
		if !in.Overwrite {
			return mcpkit.ErrorWithHints(fmt.Sprintf("%s already exists", target),
				"pass overwrite: true to replace the whole file", "or use file_edit to change part of it"), nil, nil
		}
		existing, _, err = m.readLimited(target)
		if err != nil {
			return mcpkit.ErrorWithHints(fmt.Sprintf("read existing %s: %v", target, err)), nil, nil
		}
		perm = st.Mode().Perm()
		if _, inf, derr := textenc.Decode(existing); derr == nil {
			existingInfo = inf
		}
	case !errors.Is(statErr, os.ErrNotExist):
		return mcpkit.ErrorWithHints(fmt.Sprintf("stat %s: %v", target, statErr)), nil, nil
	}

	// Encoding: explicit > existing file > UTF-8.
	enc := textenc.Info{Encoding: textenc.UTF8}
	if existing != nil && existingInfo.Encoding != "" && existingInfo.Encoding != textenc.Binary {
		enc = textenc.Info{Encoding: existingInfo.Encoding, BOM: existingInfo.BOM}
	}
	if strings.TrimSpace(in.Encoding) != "" {
		parsed, err := textenc.ParseName(in.Encoding)
		if err != nil {
			return mcpkit.ErrorWithHints(err.Error()), nil, nil
		}
		enc = parsed
	}

	// Line endings: explicit > existing file > sibling files > by extension > LF.
	var warnings []string
	eol := ""
	switch strings.ToLower(strings.TrimSpace(in.EOL)) {
	case "lf", "\n":
		eol = "\n"
	case "crlf", "\r\n":
		eol = "\r\n"
	case "", "auto":
		if existing != nil && existingInfo.EOL != "" && existingInfo.EOL != textenc.EOLNone {
			eol = existingInfo.PreferredEOL("\n")
		} else {
			eol = siblingEOL(target)
		}
	default:
		return mcpkit.ErrorWithHints(fmt.Sprintf("invalid eol %q", in.EOL), "use lf, crlf or auto"), nil, nil
	}
	content := textenc.ToEOL(in.Content, eol)

	data, err := textenc.Encode(content, enc)
	if err != nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("cannot encode content as %s: %v", enc.Encoding, err), "use encoding utf-8, or remove characters the target encoding cannot represent"), nil, nil
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("create parent directory: %v", err)), nil, nil
	}
	if err := fsutil.AtomicWrite(target, data, perm); err != nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("write %s: %v", target, err), "the file may be locked by another program"), nil, nil
	}

	sum := sha256.Sum256(data)
	finalInfo := textenc.Detect(data)
	out := fileWriteOutput{
		File:     target,
		Created:  existing == nil,
		Bytes:    len(data),
		Lines:    len(splitLines(content)),
		Encoding: finalInfo.Label(),
		SHA:      hex.EncodeToString(sum[:])[:12],
		Warnings: warnings,
	}
	if existing != nil {
		if oldText, _, derr := textenc.Decode(existing); derr == nil {
			out.Diff = textdiff.Unified(filepath.Base(target), textenc.ToEOL(oldText, "\n"), textenc.ToEOL(content, "\n"))
		}
		out.Warnings = append(out.Warnings, syntaxWarnings(target, existing, data)...)
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

// siblingEOL picks the line ending used by most files with the same extension
// in the target directory; scripts that Windows requires CRLF for default to
// CRLF; everything else defaults to LF.
func siblingEOL(target string) string {
	ext := strings.ToLower(filepath.Ext(target))
	switch ext {
	case ".bat", ".cmd":
		return "\r\n"
	}
	entries, err := os.ReadDir(filepath.Dir(target))
	if err == nil {
		crlf, lf, checked := 0, 0, 0
		for _, e := range entries {
			if checked >= 20 || e.IsDir() || strings.ToLower(filepath.Ext(e.Name())) != ext || ext == "" {
				continue
			}
			data, err := os.ReadFile(filepath.Join(filepath.Dir(target), e.Name()))
			if err != nil || len(data) > 1<<20 {
				continue
			}
			checked++
			_, inf, err := textenc.Decode(data)
			if err != nil {
				continue
			}
			switch inf.PreferredEOL("") {
			case "\r\n":
				crlf++
			case "\n":
				lf++
			}
		}
		if crlf > lf {
			return "\r\n"
		}
		if lf > 0 {
			return "\n"
		}
	}
	return "\n"
}
