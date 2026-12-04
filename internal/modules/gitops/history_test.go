package gitops

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func setupHistoryRepo(t *testing.T) (string, *Module) {
	t.Helper()
	requireGit(t)
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	initRepoWithCommit(t, repo, "a.txt", "line1\nline2\nline3\n", "init: 初始提交")
	gitExec(t, repo, "config", "core.autocrlf", "false")
	write(t, filepath.Join(repo, "src", "login.ts"), "export function login() {\n  return 1\n}\n")
	gitExec(t, repo, "add", "-A")
	gitExec(t, repo, "commit", "-m", "feat: add login")
	write(t, filepath.Join(repo, "src", "login.ts"), "export function login() {\n  return 2\n}\n")
	gitExec(t, repo, "commit", "-am", "fix: login returns 2")
	return repo, newTestModule(t, root)
}

func TestGitDiffBudgetsEOLAndUntracked(t *testing.T) {
	repo, m := setupHistoryRepo(t)
	ctx := context.Background()

	// Unstaged: a real edit, a CRLF-only change, a huge change and an untracked file.
	write(t, filepath.Join(repo, "src", "login.ts"), "export function login() {\n  return 3\n}\n")
	write(t, filepath.Join(repo, "a.txt"), "line1\r\nline2\r\nline3\r\n")
	write(t, filepath.Join(repo, "big.txt"), "seed\n")
	gitExec(t, repo, "add", "big.txt")
	gitExec(t, repo, "commit", "-m", "big seed")
	write(t, filepath.Join(repo, "big.txt"), strings.Repeat("a long changed line of text\n", 2000))
	write(t, filepath.Join(repo, "new.md"), "untracked\n")

	res, _, _ := m.handleGitDiff(ctx, nil, gitDiffInput{Path: repo, MaxBytesPerFile: 2000})
	out := resultText(t, res)
	for _, want := range []string{
		"unstaged changes", "src/login.ts", "-  return 2", "+  return 3",
		"a.txt (line endings only)", "differ only in CRLF/LF",
		"more bytes of this file's patch omitted", `paths: ["big.txt"]`,
		"1 untracked file(s) are not part of the diff: new.md",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("git_diff output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "diff --git a/a.txt") {
		t.Error("EOL-only file patch should be omitted")
	}
	if len(out) > 9000 {
		t.Errorf("per-file budget not applied: %d bytes", len(out))
	}

	// Limit to a file via path, stat only.
	res, _, _ = m.handleGitDiff(ctx, nil, gitDiffInput{Path: filepath.Join(repo, "src", "login.ts"), StatOnly: true})
	out = resultText(t, res)
	if !strings.Contains(out, "1 file(s)") || strings.Contains(out, "big.txt") || strings.Contains(out, "diff --git") {
		t.Errorf("path-limited stat diff:\n%s", out)
	}

	// Staged.
	gitExec(t, repo, "add", "src/login.ts")
	res, _, _ = m.handleGitDiff(ctx, nil, gitDiffInput{Path: repo, Staged: true})
	if out := resultText(t, res); !strings.Contains(out, "staged changes") || !strings.Contains(out, "+  return 3") || strings.Contains(out, "big.txt") {
		t.Errorf("staged diff:\n%s", out)
	}

	// Not a repository.
	notRepo := filepath.Join(filepath.Dir(repo), "plain")
	_ = os.MkdirAll(notRepo, 0o755)
	res, _, _ = m.handleGitDiff(ctx, nil, gitDiffInput{Path: notRepo})
	if !res.IsError || !strings.Contains(resultText(t, res), "not inside a git repository") {
		t.Errorf("expected not-a-repo error: %s", resultText(t, res))
	}
}

func TestGitLogShowBlame(t *testing.T) {
	repo, m := setupHistoryRepo(t)
	ctx := context.Background()

	res, _, _ := m.handleGitLog(ctx, nil, gitLogInput{Path: repo})
	lg := decodeResult[gitLogOutput](t, res)
	if lg.Count != 3 || lg.Commits[0].Subject != "fix: login returns 2" || lg.Commits[2].Subject != "init: 初始提交" || lg.Commits[0].Author != "Test Author" {
		t.Fatalf("git_log: %+v", lg)
	}
	res, _, _ = m.handleGitLog(ctx, nil, gitLogInput{Path: filepath.Join(repo, "src"), WithFiles: true})
	lg = decodeResult[gitLogOutput](t, res)
	if lg.Count != 2 || len(lg.Commits[1].Files) != 1 || lg.Commits[1].Files[0] != "A src/login.ts" {
		t.Fatalf("git_log path filter + files: %+v", lg)
	}
	res, _, _ = m.handleGitLog(ctx, nil, gitLogInput{Path: repo, Grep: "LOGIN", MaxCount: 1})
	lg = decodeResult[gitLogOutput](t, res)
	if lg.Count != 1 || !lg.More {
		t.Fatalf("git_log grep + max_count: %+v", lg)
	}
	res, _, _ = m.handleGitLog(ctx, nil, gitLogInput{Path: repo, Author: "nobody"})
	if lg = decodeResult[gitLogOutput](t, res); lg.Count != 0 || len(lg.Hints) == 0 {
		t.Fatalf("git_log no match hint: %+v", lg)
	}

	res, _, _ = m.handleGitShow(ctx, nil, gitShowInput{Path: repo})
	show := resultText(t, res)
	for _, want := range []string{"fix: login returns 2", "author Test Author", "1 file(s) changed", "src/login.ts", "+  return 2"} {
		if !strings.Contains(show, want) {
			t.Errorf("git_show missing %q:\n%s", want, show)
		}
	}
	res, _, _ = m.handleGitShow(ctx, nil, gitShowInput{Path: repo, Commit: "HEAD~1", StatOnly: true})
	if show := resultText(t, res); !strings.Contains(show, "feat: add login") || strings.Contains(show, "diff --git") {
		t.Errorf("git_show stat_only:\n%s", show)
	}
	res, _, _ = m.handleGitShow(ctx, nil, gitShowInput{Path: repo, Commit: "--output=x"})
	if !res.IsError {
		t.Error("option-looking commit must be rejected")
	}

	res, _, _ = m.handleGitBlame(ctx, nil, gitBlameInput{Path: filepath.Join(repo, "src", "login.ts")})
	bl := decodeResult[gitBlameOutput](t, res)
	if len(bl.Ranges) != 3 || bl.Ranges[0].Lines != "1" || bl.Ranges[1].Summary != "fix: login returns 2" || bl.Ranges[1].Code[0] != "  return 2" ||
		bl.Ranges[0].Summary != "feat: add login" || bl.Ranges[1].Author != "Test Author" {
		t.Fatalf("git_blame ranges: %+v", bl)
	}
	res, _, _ = m.handleGitBlame(ctx, nil, gitBlameInput{Path: filepath.Join(repo, "a.txt"), StartLine: 1, EndLine: 3})
	bl = decodeResult[gitBlameOutput](t, res)
	if len(bl.Ranges) != 1 || bl.Ranges[0].Lines != "1-3" || len(bl.Ranges[0].Code) != 3 {
		t.Fatalf("git_blame merges consecutive lines: %+v", bl)
	}
	res, _, _ = m.handleGitBlame(ctx, nil, gitBlameInput{Path: filepath.Join(repo, "a.txt"), StartLine: 50})
	if !res.IsError || !strings.Contains(resultText(t, res), "past the end") {
		t.Errorf("blame past end hint: %s", resultText(t, res))
	}
}

func TestWorkspaceStatusCompactAndEOL(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	clean := filepath.Join(root, "clean")
	initRepoWithCommit(t, clean, "a.txt", "x\n", "c")
	eol := filepath.Join(root, "eol")
	initRepoWithCommit(t, eol, "f0.txt", "x\n", "c")
	gitExec(t, eol, "config", "core.autocrlf", "false")
	for i := 0; i < 25; i++ {
		write(t, filepath.Join(eol, "f"+string(rune('a'+i))+".txt"), "one\ntwo\n")
	}
	gitExec(t, eol, "add", "-A")
	gitExec(t, eol, "commit", "-m", "files")
	for i := 0; i < 25; i++ {
		write(t, filepath.Join(eol, "f"+string(rune('a'+i))+".txt"), "one\r\ntwo\r\n")
	}
	m := newTestModule(t, root)
	res, _, _ := m.handleWorkspaceGitStatus(context.Background(), nil, workspaceGitStatusInput{Path: root})
	out := decodeResult[workspaceGitStatusOutput](t, res)
	if len(out.Clean) != 1 || !strings.HasPrefix(out.Clean[0], "clean [") || len(out.Repos) != 1 || !out.Repos[0].EOLOnly ||
		len(out.Hints) != 1 || !strings.Contains(out.Hints[0], "line-ending") {
		t.Fatalf("compact/eol output: %+v", out)
	}
	res, _, _ = m.handleWorkspaceGitStatus(context.Background(), nil, workspaceGitStatusInput{Path: root, Verbose: true})
	if out = decodeResult[workspaceGitStatusOutput](t, res); len(out.Repos) != 2 || len(out.Clean) != 0 {
		t.Fatalf("verbose output: %+v", out)
	}
}
