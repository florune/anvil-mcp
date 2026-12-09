package files

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/florune/anvil-mcp/internal/fsutil"
	"github.com/florune/anvil-mcp/internal/mcpkit"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type fileOpsInput struct {
	Action    string `json:"action" jsonschema:"mkdir, move, copy or delete"`
	Path      string `json:"path" jsonschema:"Source (move/copy/delete) or directory to create (mkdir)"`
	To        string `json:"to,omitempty" jsonschema:"Destination for move/copy. An existing directory receives the item inside it"`
	Overwrite bool   `json:"overwrite,omitempty" jsonschema:"Replace an existing destination file (move/copy)"`
	Permanent bool   `json:"permanent,omitempty" jsonschema:"delete only: delete permanently instead of moving to the Recycle Bin"`
}

type fileOpsOutput struct {
	Action   string `json:"action"`
	Path     string `json:"path"`
	To       string `json:"to,omitempty"`
	Files    int    `json:"files"`
	Bytes    int64  `json:"bytes"`
	Recycled bool   `json:"recycled,omitempty"`
	Note     string `json:"note,omitempty"`
}

func (m *Module) registerFileOps(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "file_ops",
		Description: "Use instead of New-Item -ItemType Directory / Move-Item / Copy-Item / Remove-Item (and mkdir/move/xcopy/del). " +
			"Creates directories, moves/renames (across drives too), copies files or whole directories, and deletes - by default to the Recycle Bin " +
			"so it can be undone (permanent: true to really delete). Paths stay inside allowed roots; a root itself can never be deleted or moved. " +
			"Example: {action: \"move\", path: \"src/old.ts\", to: \"src/utils/new.ts\"}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "File Operations",
			ReadOnlyHint:    false,
			DestructiveHint: mcpkit.BoolPtr(true),
			IdempotentHint:  false,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleFileOps)
}

func (m *Module) handleFileOps(_ context.Context, _ *mcp.CallToolRequest, in fileOpsInput) (*mcp.CallToolResult, any, error) {
	action := strings.ToLower(strings.TrimSpace(in.Action))
	if strings.TrimSpace(in.Path) == "" {
		return mcpkit.ErrorWithHints("path is required"), nil, nil
	}
	switch action {
	case "mkdir":
		dir, err := m.guard.ResolveForWrite(in.Path)
		if err != nil {
			return mcpkit.ErrorWithHints(err.Error()), nil, nil
		}
		if st, err := os.Stat(dir); err == nil && !st.IsDir() {
			return mcpkit.ErrorWithHints(fmt.Sprintf("%s exists and is a file", dir)), nil, nil
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return mcpkit.ErrorWithHints(err.Error()), nil, nil
		}
		return mcpkit.JSON(fileOpsOutput{Action: action, Path: dir}, m.maxOutputBytes()), nil, nil
	case "move", "copy", "delete":
	default:
		return mcpkit.ErrorWithHints(fmt.Sprintf("unknown action %q", in.Action), "use mkdir, move, copy or delete"), nil, nil
	}

	src, err := m.guard.ResolveExisting(in.Path)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error(), "use file_find to locate the item"), nil, nil
	}
	if action != "copy" && m.isProtected(src) {
		return mcpkit.ErrorWithHints(fmt.Sprintf("refusing to %s %s: it is an allowed root or the workspace root", action, src)), nil, nil
	}
	files, bytes := countTree(src)

	if action == "delete" {
		out := fileOpsOutput{Action: action, Path: src, Files: files, Bytes: bytes}
		if !in.Permanent && fsutil.TrashSupported() {
			if err := fsutil.MoveToTrash(src); err != nil {
				return mcpkit.ErrorWithHints(fmt.Sprintf("move %s to the Recycle Bin: %v", src, err),
					"the item may be open in another program; pass permanent: true only if you are sure"), nil, nil
			}
			out.Recycled = true
			out.Note = "moved to the Recycle Bin (restore it from there if needed)"
		} else {
			if !in.Permanent {
				return mcpkit.ErrorWithHints("no Recycle Bin on this platform", "pass permanent: true to delete"), nil, nil
			}
			if err := os.RemoveAll(src); err != nil {
				return mcpkit.ErrorWithHints(fmt.Sprintf("delete %s: %v", src, err)), nil, nil
			}
			out.Note = "permanently deleted"
		}
		return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
	}

	if strings.TrimSpace(in.To) == "" {
		return mcpkit.ErrorWithHints("to is required for " + action), nil, nil
	}
	dst, err := m.guard.ResolveForWrite(in.To)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}
	if st, err := os.Stat(dst); err == nil && st.IsDir() {
		dst = filepath.Join(dst, filepath.Base(src))
	}
	if samePath(src, dst) {
		return mcpkit.ErrorWithHints("source and destination are the same"), nil, nil
	}
	srcInfo, _ := os.Stat(src)
	if srcInfo.IsDir() && isInside(dst, src) {
		return mcpkit.ErrorWithHints(fmt.Sprintf("cannot %s a directory into itself", action)), nil, nil
	}
	if st, err := os.Stat(dst); err == nil {
		if st.IsDir() || srcInfo.IsDir() {
			return mcpkit.ErrorWithHints(fmt.Sprintf("%s already exists", dst), "choose another destination; directories are never merged or replaced"), nil, nil
		}
		if !in.Overwrite {
			return mcpkit.ErrorWithHints(fmt.Sprintf("%s already exists", dst), "pass overwrite: true to replace it"), nil, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}

	out := fileOpsOutput{Action: action, Path: src, To: dst, Files: files, Bytes: bytes}
	switch action {
	case "copy":
		if err := copyTree(src, dst); err != nil {
			return mcpkit.ErrorWithHints(fmt.Sprintf("copy: %v", err)), nil, nil
		}
	case "move":
		if err := os.Rename(src, dst); err != nil {
			// Different volume (or a locked rename): copy then remove.
			if cerr := copyTree(src, dst); cerr != nil {
				return mcpkit.ErrorWithHints(fmt.Sprintf("move: %v (copy fallback: %v)", err, cerr), "a file may be open in another program"), nil, nil
			}
			if rerr := os.RemoveAll(src); rerr != nil {
				out.Note = "copied to the destination but the source could not be removed: " + rerr.Error()
			}
		}
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

// isProtected reports whether p is an allowed root or the workspace base.
func (m *Module) isProtected(p string) bool {
	for _, r := range append(m.guard.AllowedRoots(), m.guard.Base()) {
		if samePath(p, r) {
			return true
		}
	}
	return false
}

func samePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}

func isInside(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "."
}

func countTree(p string) (int, int64) {
	files, bytes := 0, int64(0)
	_ = filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files++
			if info, err := d.Info(); err == nil {
				bytes += info.Size()
			}
		}
		return nil
	})
	return files, bytes
}

// copyTree copies a file or directory (symlinks are skipped).
func copyTree(src, dst string) error {
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return copyFile(src, dst, st.Mode().Perm())
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyFile(p, target, info.Mode().Perm())
	})
}

func copyFile(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".anvil-copy-*")
	if err != nil {
		return err
	}
	_, err = io.Copy(tmp, in)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		_ = os.Chmod(tmp.Name(), perm)
		err = os.Rename(tmp.Name(), dst)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}
