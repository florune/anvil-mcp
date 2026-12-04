package gitops

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not found in PATH")
	}
}

func newTestModule(t *testing.T, root string) *Module {
	t.Helper()
	guard, err := security.NewGuard([]string{root})
	if err != nil {
		t.Fatalf("NewGuard failed: %v", err)
	}
	cfg := config.Default()
	return New(cfg.Git, cfg.Security, guard)
}

func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil {
		t.Fatal("nil CallToolResult")
	}
	if len(res.Content) != 1 {
		t.Fatalf("len(Content) = %d, want 1", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("Content[0] = %T, want *mcp.TextContent", res.Content[0])
	}
	return tc.Text
}

func decodeResult[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", resultText(t, res))
	}
	var out T
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatalf("unmarshal result JSON failed: %v\nraw:\n%s", err, resultText(t, res))
	}
	return out
}

func gitExec(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
}

func initRepoWithCommit(t *testing.T, dir, initialFile, content, msg string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitExec(t, dir, "init")
	gitExec(t, dir, "config", "user.name", "Test Author")
	gitExec(t, dir, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, initialFile), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	gitExec(t, dir, "add", initialFile)
	gitExec(t, dir, "commit", "-m", msg)
}

func TestModuleRegisterMCPTools(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root)
	if mod.Name() != "git" {
		t.Fatalf("Name() = %q, want git", mod.Name())
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0.0.1"}, nil)
	if err := mod.Register(srv); err != nil {
		t.Fatalf("Register failed: %v", err)
	}

	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()

	cli := mcp.NewClient(&mcp.Implementation{Name: "cli", Version: "0.0.1"}, nil)
	cs, err := cli.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	list, err := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, tool := range list.Tools {
		got[tool.Name] = true
	}
	for _, want := range []string{"git_digest", "workspace_git_status"} {
		if !got[want] {
			t.Errorf("expected tool %q to be registered", want)
		}
	}
	if err := mod.Close(); err != nil {
		t.Errorf("Close failed: %v", err)
	}
}

func TestGitDigestAndBaseRef(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	repo := filepath.Join(root, "demo-repo")

	initRepoWithCommit(t, repo, "README.md", "# Demo\n", "initial commit")
	gitExec(t, repo, "tag", "v0.1.0")

	// Second commit so base_ref v0.1.0...HEAD has a diff.
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package main\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitExec(t, repo, "add", "app.go")
	gitExec(t, repo, "commit", "-m", "add app.go")

	// Staged change, unstaged change, and untracked file.
	if err := os.WriteFile(filepath.Join(repo, "staged.txt"), []byte("staged content\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitExec(t, repo, "add", "staged.txt")

	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# Demo Updated\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "untracked.txt"), []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mod := newTestModule(t, root)
	res, _, _ := mod.handleGitDigest(context.Background(), nil, gitDigestInput{
		Path:     repo,
		LogCount: 5,
		BaseRef:  "v0.1.0",
	})
	out := decodeResult[gitDigestOutput](t, res)

	if out.HeadCommit == nil || out.HeadCommit.Subject != "add app.go" {
		t.Errorf("unexpected HeadCommit: %+v", out.HeadCommit)
	}
	if len(out.RecentCommits) != 2 {
		t.Errorf("expected 2 commits, got %d: %+v", len(out.RecentCommits), out.RecentCommits)
	}
	if len(out.Staged) != 1 || out.Staged[0] != "staged.txt" {
		t.Errorf("Staged = %v, want [staged.txt]", out.Staged)
	}
	if len(out.Unstaged) != 1 || out.Unstaged[0] != "README.md" {
		t.Errorf("Unstaged = %v, want [README.md]", out.Unstaged)
	}
	if len(out.Untracked) != 1 || out.Untracked[0] != "untracked.txt" {
		t.Errorf("Untracked = %v, want [untracked.txt]", out.Untracked)
	}
	if !strings.Contains(out.DiffStat, "[staged]") || !strings.Contains(out.DiffStat, "[unstaged]") {
		t.Errorf("expected staged and unstaged diff_stat, got:\n%s", out.DiffStat)
	}
	if !strings.Contains(out.BaseDiffStat, "app.go") {
		t.Errorf("expected app.go in base_diff_stat, got:\n%s", out.BaseDiffStat)
	}
}

func TestGitDigestFlagInjectionAndPathGuard(t *testing.T) {
	requireGit(t)
	base := t.TempDir()
	allowed := filepath.Join(base, "allowed")
	outside := filepath.Join(base, "outside")
	repo := filepath.Join(allowed, "repo")
	initRepoWithCommit(t, repo, "a.txt", "a\n", "init")
	initRepoWithCommit(t, outside, "b.txt", "b\n", "init")

	mod := newTestModule(t, allowed)

	// Flag injection in base_ref MUST be rejected.
	for _, badRef := range []string{"--exec=calc", "-n", "main..HEAD", "bad ref"} {
		res, _, _ := mod.handleGitDigest(context.Background(), nil, gitDigestInput{
			Path:    repo,
			BaseRef: badRef,
		})
		if !res.IsError {
			t.Errorf("expected base_ref %q to be rejected", badRef)
		}
	}

	// Path outside allowed roots MUST be rejected.
	if res, _, _ := mod.handleGitDigest(context.Background(), nil, gitDigestInput{Path: outside}); !res.IsError {
		t.Error("git_digest must reject outside path")
	}
	if res, _, _ := mod.handleWorkspaceGitStatus(context.Background(), nil, workspaceGitStatusInput{Path: outside}); !res.IsError {
		t.Error("workspace_git_status must reject outside path")
	}
}

func TestWorkspaceGitStatus(t *testing.T) {
	requireGit(t)
	root := t.TempDir()

	cleanRepo := filepath.Join(root, "alpha-clean")
	dirtyRepo := filepath.Join(root, "beta-dirty")
	initRepoWithCommit(t, cleanRepo, "a.txt", "clean\n", "clean head")
	initRepoWithCommit(t, dirtyRepo, "b.txt", "dirty\n", "dirty head")
	if err := os.WriteFile(filepath.Join(dirtyRepo, "extra.txt"), []byte("untracked\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	mod := newTestModule(t, root)

	// All repos.
	resAll, _, _ := mod.handleWorkspaceGitStatus(context.Background(), nil, workspaceGitStatusInput{
		Path: root,
	})
	outAll := decodeResult[workspaceGitStatusOutput](t, resAll)
	if outAll.TotalRepos != 2 || outAll.DirtyRepos != 1 || outAll.ReturnedRepos != 2 {
		t.Fatalf("unexpected all workspace status: %+v", outAll)
	}

	// Dirty-only filter.
	resDirty, _, _ := mod.handleWorkspaceGitStatus(context.Background(), nil, workspaceGitStatusInput{
		Path:      root,
		DirtyOnly: true,
	})
	outDirty := decodeResult[workspaceGitStatusOutput](t, resDirty)
	if outDirty.ReturnedRepos != 1 || outDirty.Repos[0].Name != "beta-dirty" || !outDirty.Repos[0].Dirty || outDirty.Repos[0].UntrackedCount != 1 || outDirty.Repos[0].HeadSubject != "dirty head" {
		t.Errorf("unexpected dirty_only workspace status: %+v", outDirty)
	}
}
