package files

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileOps(t *testing.T) {
	m, root := newMod(t)
	ops := func(in fileOpsInput) (fileOpsOutput, string, bool) {
		t.Helper()
		res, _, _ := m.handleFileOps(bg, nil, in)
		if res.IsError {
			return fileOpsOutput{}, text(t, res), true
		}
		return decode[fileOpsOutput](t, res), "", false
	}
	exists := func(rel string) bool {
		_, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		return err == nil
	}

	if _, msg, isErr := ops(fileOpsInput{Action: "mkdir", Path: "a/b/c"}); isErr || !exists("a/b/c") {
		t.Fatalf("mkdir: %s", msg)
	}
	put(t, filepath.Join(root, "src", "util.ts"), []byte("export const x = 1\n"))
	put(t, filepath.Join(root, "src", "deep", "y.ts"), []byte("y\n"))

	// copy a directory
	out, msg, isErr := ops(fileOpsInput{Action: "copy", Path: "src", To: "backup/src"})
	if isErr || out.Files != 2 || !exists("backup/src/deep/y.ts") || !exists("src/util.ts") {
		t.Fatalf("copy dir: %+v %s", out, msg)
	}
	// move a file into an existing directory
	if _, msg, isErr := ops(fileOpsInput{Action: "move", Path: "src/util.ts", To: "a"}); isErr || !exists("a/util.ts") || exists("src/util.ts") {
		t.Fatalf("move into dir: %s", msg)
	}
	// rename
	if _, msg, isErr := ops(fileOpsInput{Action: "move", Path: "a/util.ts", To: "a/helpers.ts"}); isErr || !exists("a/helpers.ts") {
		t.Fatalf("rename: %s", msg)
	}
	// overwrite guard
	put(t, filepath.Join(root, "a", "other.ts"), []byte("o\n"))
	if _, msg, isErr := ops(fileOpsInput{Action: "copy", Path: "a/other.ts", To: "a/helpers.ts"}); !isErr || !strings.Contains(msg, "overwrite: true") {
		t.Fatalf("overwrite guard: %s", msg)
	}
	if _, msg, isErr := ops(fileOpsInput{Action: "copy", Path: "a/other.ts", To: "a/helpers.ts", Overwrite: true}); isErr {
		t.Fatalf("overwrite: %s", msg)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "a", "helpers.ts")); string(b) != "o\n" {
		t.Fatalf("overwrite content: %q", b)
	}
	// a directory into itself
	if _, msg, isErr := ops(fileOpsInput{Action: "copy", Path: "src", To: "src/deep/again"}); !isErr || !strings.Contains(msg, "into itself") {
		t.Fatalf("self copy: %s", msg)
	}
	// roots are protected
	if _, msg, isErr := ops(fileOpsInput{Action: "delete", Path: root, Permanent: true}); !isErr || !strings.Contains(msg, "refusing") {
		t.Fatalf("root delete: %s", msg)
	}
	// outside roots
	if _, _, isErr := ops(fileOpsInput{Action: "copy", Path: "a/other.ts", To: filepath.Join(os.TempDir(), "x.ts")}); !isErr {
		t.Fatal("copy outside roots must fail")
	}
	// permanent delete
	out, msg, isErr = ops(fileOpsInput{Action: "delete", Path: "backup", Permanent: true})
	if isErr || exists("backup") || out.Files != 2 || out.Recycled {
		t.Fatalf("permanent delete: %+v %s", out, msg)
	}
	if _, msg, isErr := ops(fileOpsInput{Action: "explode", Path: "a"}); !isErr || !strings.Contains(msg, "mkdir, move, copy or delete") {
		t.Fatalf("unknown action: %s", msg)
	}
}

// TestFileOpsRecycleBin really uses the Recycle Bin; opt in with ANVIL_TEST_RECYCLE=1.
func TestFileOpsRecycleBin(t *testing.T) {
	if os.Getenv("ANVIL_TEST_RECYCLE") == "" {
		t.Skip("set ANVIL_TEST_RECYCLE=1 to send a small temp file to the Recycle Bin")
	}
	m, root := newMod(t)
	put(t, filepath.Join(root, "anvil-recycle-test.txt"), []byte("safe to delete\n"))
	res, _, _ := m.handleFileOps(bg, nil, fileOpsInput{Action: "delete", Path: "anvil-recycle-test.txt"})
	out := decode[fileOpsOutput](t, res)
	if !out.Recycled {
		t.Fatalf("expected recycled: %+v", out)
	}
	if _, err := os.Stat(filepath.Join(root, "anvil-recycle-test.txt")); err == nil {
		t.Fatal("file still exists after moving to the Recycle Bin")
	}
}
