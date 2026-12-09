package gitops

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/florune/anvil-mcp/internal/mcpkit"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxGitLogCap      = 50
	maxStatusFileList = 100
	maxDiffStatBytes  = 8192
)

type gitDigestInput struct {
	Path     string `json:"path" jsonschema:"Git repository directory path inside allowed roots"`
	LogCount int    `json:"log_count,omitempty" jsonschema:"Number of recent commits to include (default from config, max 50)"`
	BaseRef  string `json:"base_ref,omitempty" jsonschema:"Optional base git ref (e.g. main, origin/main) to include diff --stat base_ref...HEAD"`
}

type gitCommit struct {
	Hash    string `json:"hash"`
	Author  string `json:"author"`
	Date    string `json:"date"`
	Subject string `json:"subject"`
}

type gitHeadCommit struct {
	Hash    string `json:"hash"`
	Subject string `json:"subject"`
}

type gitDigestOutput struct {
	RepoRoot      string         `json:"repo_root"`
	Branch        string         `json:"branch"`
	HeadCommit    *gitHeadCommit `json:"head_commit,omitempty"`
	Upstream      string         `json:"upstream,omitempty"`
	Ahead         int            `json:"ahead"`
	Behind        int            `json:"behind"`
	Staged        []string       `json:"staged,omitempty"`
	Unstaged      []string       `json:"unstaged,omitempty"`
	Untracked     []string       `json:"untracked,omitempty"`
	Conflicts     []string       `json:"conflicts,omitempty"`
	DiffStat      string         `json:"diff_stat,omitempty"`
	BaseDiffStat  string         `json:"base_diff_stat,omitempty"`
	RecentCommits []gitCommit    `json:"recent_commits,omitempty"`
}

func (m *Module) registerGitDigest(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "git_digest",
		Description: "Prefer this over running multiple sequential git status/branch/diff/log shell commands. " +
			"Returns repository root, current branch, upstream ahead/behind, staged/unstaged/untracked/conflicted files, " +
			"working-tree and staged diff stats, optional base_ref...HEAD diff stat, and recent commits in a single call.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Git Repository Digest",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleGitDigest)
}

func (m *Module) handleGitDigest(ctx context.Context, _ *mcp.CallToolRequest, in gitDigestInput) (*mcp.CallToolResult, any, error) {
	resolved, err := m.guard.ResolveExisting(in.Path)
	if err != nil {
		return mcpkit.Error("invalid path: %v", err), nil, nil
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return mcpkit.Error("stat path: %v", err), nil, nil
	}
	if !info.IsDir() {
		return mcpkit.Error("path %q is not a directory", in.Path), nil, nil
	}

	baseRef := strings.TrimSpace(in.BaseRef)
	if baseRef != "" {
		if err := validateGitRef(baseRef); err != nil {
			return mcpkit.Error("invalid base_ref: %v", err), nil, nil
		}
	}

	logCount := in.LogCount
	if logCount <= 0 {
		logCount = m.cfg.DefaultLogCount
	}
	if logCount <= 0 {
		logCount = 10
	}
	if logCount > maxGitLogCap {
		logCount = maxGitLogCap
	}

	// Verify directory is inside a git repository and confirm repo root is within allowed roots.
	topOut, topErr, err := runGit(ctx, resolved, "rev-parse", "--show-toplevel")
	if err != nil {
		return mcpkit.Error("not a git repository (or git unavailable): %s", strings.TrimSpace(topErr)), nil, nil
	}
	repoRootRaw := strings.TrimSpace(topOut)
	repoRoot, err := m.guard.ResolveExisting(repoRootRaw)
	if err != nil {
		return mcpkit.Error("git repository root is outside allowed roots: %v", err), nil, nil
	}

	// 1. Porcelain v2 status with branch info.
	statusOut, statusErr, err := runGit(ctx, repoRoot, "status", "--porcelain=v2", "--branch")
	if err != nil {
		return mcpkit.Error("git status failed: %s", strings.TrimSpace(statusErr)), nil, nil
	}
	st := parsePorcelainV2(statusOut)

	// 2. Recent commits (may fail on an unborn repo with 0 commits — treat gracefully).
	var commits []gitCommit
	var headCommit *gitHeadCommit
	logOut, _, logErr := runGit(ctx, repoRoot, "log", "-n", strconv.Itoa(logCount), "--format=%h%x1f%an%x1f%aI%x1f%s")
	if logErr == nil && strings.TrimSpace(logOut) != "" {
		commits = parseGitLog(logOut)
		if len(commits) > 0 {
			headCommit = &gitHeadCommit{
				Hash:    commits[0].Hash,
				Subject: commits[0].Subject,
			}
		}
	}

	// 3. Diff stat (staged + unstaged).
	var diffParts []string
	if stagedStat, _, err := runGit(ctx, repoRoot, "diff", "--cached", "--stat"); err == nil {
		if trimmed := strings.TrimSpace(stagedStat); trimmed != "" {
			diffParts = append(diffParts, "[staged]\n"+trimmed)
		}
	}
	if unstagedStat, _, err := runGit(ctx, repoRoot, "diff", "--stat"); err == nil {
		if trimmed := strings.TrimSpace(unstagedStat); trimmed != "" {
			diffParts = append(diffParts, "[unstaged]\n"+trimmed)
		}
	}
	diffStat := strings.Join(diffParts, "\n\n")
	if len(diffStat) > maxDiffStatBytes {
		diffStat = mcpkit.TruncateEllipsis(diffStat, maxDiffStatBytes)
	}

	// 4. Optional base_ref...HEAD diff stat.
	var baseDiffStat string
	if baseRef != "" {
		baseOut, baseErr, err := runGit(ctx, repoRoot, "diff", "--stat", baseRef+"...HEAD", "--")
		if err != nil {
			return mcpkit.Error("git diff against base_ref %q failed: %s", baseRef, strings.TrimSpace(baseErr)), nil, nil
		}
		baseDiffStat = strings.TrimSpace(baseOut)
		if len(baseDiffStat) > maxDiffStatBytes {
			baseDiffStat = mcpkit.TruncateEllipsis(baseDiffStat, maxDiffStatBytes)
		}
	}

	out := gitDigestOutput{
		RepoRoot:      repoRoot,
		Branch:        st.Branch,
		HeadCommit:    headCommit,
		Upstream:      st.Upstream,
		Ahead:         st.Ahead,
		Behind:        st.Behind,
		Staged:        capStringList(st.Staged, maxStatusFileList),
		Unstaged:      capStringList(st.Unstaged, maxStatusFileList),
		Untracked:     capStringList(st.Untracked, maxStatusFileList),
		Conflicts:     capStringList(st.Conflicts, maxStatusFileList),
		DiffStat:      diffStat,
		BaseDiffStat:  baseDiffStat,
		RecentCommits: commits,
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

func validateGitRef(ref string) error {
	if strings.HasPrefix(ref, "-") {
		return fmt.Errorf("ref %q must not start with '-'", ref)
	}
	if strings.Contains(ref, "..") {
		return fmt.Errorf("ref %q must not contain '..'", ref)
	}
	for _, r := range ref {
		if r <= 0x20 || r == 0x7f {
			return fmt.Errorf("ref %q must not contain whitespace or control characters", ref)
		}
	}
	return nil
}

func parseGitLog(raw string) []gitCommit {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	commits := make([]gitCommit, 0, len(lines))
	for _, line := range lines {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\x1f", 4)
		if len(parts) < 4 {
			continue
		}
		commits = append(commits, gitCommit{
			Hash:    parts[0],
			Author:  parts[1],
			Date:    parts[2],
			Subject: mcpkit.TruncateEllipsis(parts[3], 200),
		})
	}
	return commits
}

func capStringList(items []string, limit int) []string {
	if len(items) == 0 {
		return nil
	}
	if len(items) <= limit {
		return items
	}
	extra := len(items) - limit
	capped := make([]string, limit+1)
	copy(capped, items[:limit])
	capped[limit] = fmt.Sprintf("... (+%d more)", extra)
	return capped
}
