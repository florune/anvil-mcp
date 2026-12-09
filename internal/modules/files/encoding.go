package files

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/florune/anvil-mcp/internal/fsutil"
	"github.com/florune/anvil-mcp/internal/globx"
	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/textenc"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxEncodingFiles = 2000

type encodingToolInput struct {
	Path     string `json:"path,omitempty" jsonschema:"File or directory (default: the workspace root)"`
	Glob     string `json:"glob,omitempty" jsonschema:"Comma-separated globs for directories, e.g. *.cs,*.ts or src/**/*.java (default: all text files)"`
	Action   string `json:"action,omitempty" jsonschema:"detect (default) or convert"`
	Encoding string `json:"encoding,omitempty" jsonschema:"convert: target encoding utf-8, utf-8-bom, utf-16le or gbk (default: keep)"`
	EOL      string `json:"eol,omitempty" jsonschema:"convert: target line endings lf or crlf (default: keep)"`
	DryRun   *bool  `json:"dry_run,omitempty" jsonschema:"convert: preview only (default true); pass false to write"`
	MaxFiles int    `json:"max_files,omitempty" jsonschema:"Maximum files to process (default 500, max 2000)"`
}

type encodingFile struct {
	File    string `json:"file"`
	Before  string `json:"before"`
	After   string `json:"after,omitempty"`
	Changed bool   `json:"changed,omitempty"`
	Error   string `json:"error,omitempty"`
}

type encodingToolOutput struct {
	Root      string         `json:"root"`
	Action    string         `json:"action"`
	DryRun    bool           `json:"dry_run,omitempty"`
	Summary   map[string]int `json:"summary" jsonschema:"File counts per encoding/line-ending label"`
	Changed   int            `json:"changed,omitempty"`
	Files     []encodingFile `json:"files"`
	Truncated bool           `json:"truncated,omitempty"`
	Hints     []string       `json:"hints,omitempty"`
}

func (m *Module) registerEncodingTool(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "encoding_tool",
		Description: "Detect or convert text encodings, BOM and line endings for a file or a whole directory - e.g. find the GBK files in a UTF-8 project, " +
			"or repair files that PowerShell rewrote as UTF-16. detect lists every file's encoding with a summary; convert rewrites to the target " +
			"encoding/eol (dry run by default) and refuses files whose bytes cannot be decoded losslessly. " +
			"Example: {path: \"src\", glob: \"*.cs\"} or {path: \"src\", glob: \"*.cs\", action: \"convert\", encoding: \"utf-8-bom\", eol: \"crlf\"}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Encoding Tool",
			ReadOnlyHint:    false,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  false,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleEncodingTool)
}

func (m *Module) handleEncodingTool(ctx context.Context, _ *mcp.CallToolRequest, in encodingToolInput) (*mcp.CallToolResult, any, error) {
	action := strings.ToLower(strings.TrimSpace(in.Action))
	if action == "" {
		action = "detect"
	}
	if action != "detect" && action != "convert" {
		return mcpkit.ErrorWithHints(fmt.Sprintf("unknown action %q", in.Action), "use detect or convert"), nil, nil
	}
	var target *textenc.Info
	if strings.TrimSpace(in.Encoding) != "" {
		t, err := textenc.ParseName(in.Encoding)
		if err != nil {
			return mcpkit.ErrorWithHints(err.Error()), nil, nil
		}
		target = &t
	}
	eol := ""
	switch strings.ToLower(strings.TrimSpace(in.EOL)) {
	case "":
	case "lf":
		eol = "\n"
	case "crlf":
		eol = "\r\n"
	default:
		return mcpkit.ErrorWithHints(fmt.Sprintf("invalid eol %q", in.EOL), "use lf or crlf"), nil, nil
	}
	if action == "convert" && target == nil && eol == "" {
		return mcpkit.ErrorWithHints("convert needs encoding and/or eol"), nil, nil
	}
	dryRun := true
	if in.DryRun != nil {
		dryRun = *in.DryRun
	}
	limit := in.MaxFiles
	if limit <= 0 {
		limit = 500
	}
	limit = min(limit, maxEncodingFiles)

	path := in.Path
	if strings.TrimSpace(path) == "" {
		path = m.guard.Base()
	}
	root, err := m.guard.ResolveExisting(path)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}
	var globs []string
	for _, g := range strings.Split(in.Glob, ",") {
		if g = strings.TrimSpace(g); g != "" {
			if err := globx.Validate(g); err != nil {
				return mcpkit.ErrorWithHints(fmt.Sprintf("invalid glob %q: %v", g, err)), nil, nil
			}
			globs = append(globs, g)
		}
	}

	var targets []string
	truncated := false
	if st, _ := os.Stat(root); st != nil && !st.IsDir() {
		targets = []string{root}
	} else {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || ctx.Err() != nil {
				return nil
			}
			if d.IsDir() {
				if p != root && ignoredDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type()&fs.ModeSymlink != 0 {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			if len(globs) > 0 {
				ok := false
				for _, g := range globs {
					if globx.Match(g, d.Name(), filepath.ToSlash(rel)) {
						ok = true
						break
					}
				}
				if !ok {
					return nil
				}
			}
			if len(targets) >= limit {
				truncated = true
				return filepath.SkipAll
			}
			targets = append(targets, p)
			return nil
		})
	}

	out := encodingToolOutput{Root: root, Action: action, DryRun: action == "convert" && dryRun, Summary: map[string]int{}, Files: []encodingFile{}, Truncated: truncated}
	for _, p := range targets {
		rel, _ := filepath.Rel(root, p)
		if rel == "." {
			rel = filepath.Base(p)
		}
		ef := encodingFile{File: filepath.ToSlash(rel)}
		data, info, err := m.readLimited(p)
		if err != nil {
			ef.Error = err.Error()
			out.Files = append(out.Files, ef)
			continue
		}
		text, enc, err := textenc.Decode(data)
		if err != nil {
			continue // binary files are skipped silently
		}
		ef.Before = enc.Label()
		out.Summary[ef.Before]++
		if action == "detect" {
			out.Files = append(out.Files, ef)
			continue
		}
		if enc.Lossy || !textenc.RoundTrips(data) {
			ef.Error = "skipped: bytes cannot be decoded losslessly (mixed or invalid encoding)"
			out.Files = append(out.Files, ef)
			continue
		}
		newInfo := textenc.Info{Encoding: enc.Encoding, BOM: enc.BOM}
		if target != nil {
			newInfo = *target
		}
		newText := text
		if eol != "" {
			newText = textenc.ToEOL(text, eol)
		}
		newBytes, err := textenc.Encode(newText, newInfo)
		if err != nil {
			ef.Error = "cannot encode: " + err.Error()
			out.Files = append(out.Files, ef)
			continue
		}
		ef.After = textenc.Detect(newBytes).Label()
		if string(newBytes) != string(data) {
			ef.Changed = true
			out.Changed++
			if !dryRun {
				if err := fsutil.AtomicWrite(p, newBytes, info.Mode().Perm()); err != nil {
					ef.Error = "write: " + err.Error()
				}
			}
		}
		if ef.Changed || ef.Error != "" {
			out.Files = append(out.Files, ef)
		}
	}
	sort.SliceStable(out.Files, func(i, j int) bool { return out.Files[i].File < out.Files[j].File })
	if action == "detect" && len(out.Summary) > 1 {
		out.Hints = append(out.Hints, "files use different encodings/line endings; convert with action: \"convert\" if that is unintended")
	}
	if action == "convert" && dryRun && out.Changed > 0 {
		out.Hints = append(out.Hints, "preview only: call again with dry_run: false to write")
	}
	if truncated {
		out.Hints = append(out.Hints, fmt.Sprintf("stopped after %d files; narrow path/glob or raise max_files", limit))
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}
