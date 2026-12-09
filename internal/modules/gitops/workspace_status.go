package gitops

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/florune/anvil-mcp/internal/mcpkit"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultWorkspaceDepth = 2
	maxWorkspaceDepthCap  = 4
	maxWorkspaceReposCap  = 200
)

type workspaceGitStatusInput struct {
	Path      string `json:"path" jsonschema:"Root directory inside allowed roots to scan for git repositories"`
	MaxDepth  int    `json:"max_depth,omitempty" jsonschema:"Maximum directory depth to search for repositories (default 2, max 4)"`
	DirtyOnly bool   `json:"dirty_only,omitempty" jsonschema:"If true, return only repositories with uncommitted changes (default false)"`
	MaxRepos  int    `json:"max_repos,omitempty" jsonschema:"Maximum repositories to inspect (default from config, max 200)"`
	Verbose   bool   `json:"verbose,omitempty" jsonschema:"List clean repositories in full too (default: clean repositories are collapsed into one line each in clean)"`
}

type repoStatusSummary struct {
	Name           string `json:"name"`
	RelPath        string `json:"rel_path"`
	Branch         string `json:"branch"`
	Ahead          int    `json:"ahead"`
	Behind         int    `json:"behind"`
	StagedCount    int    `json:"staged_count"`
	UnstagedCount  int    `json:"unstaged_count"`
	UntrackedCount int    `json:"untracked_count"`
	ConflictCount  int    `json:"conflict_count,omitempty"`
	Dirty          bool   `json:"dirty"`
	HeadSubject    string `json:"head_subject,omitempty"`
	// EOLOnly is set when the unstaged changes are only CRLF/LF differences
	// (typically core.autocrlf or editor settings), not real edits.
	EOLOnly bool   `json:"eol_only,omitempty"`
	Error   string `json:"error,omitempty"`
}

type workspaceGitStatusOutput struct {
	Root          string              `json:"root"`
	TotalRepos    int                 `json:"total_repos"`
	DirtyRepos    int                 `json:"dirty_repos"`
	ReturnedRepos int                 `json:"returned_repos"`
	Truncated     bool                `json:"truncated"`
	Repos         []repoStatusSummary `json:"repos"`
	// Clean lists clean repositories as "rel_path [branch]" in compact mode.
	Clean []string `json:"clean,omitempty"`
	Hints []string `json:"hints,omitempty"`
}

var skipScanDirs = map[string]struct{}{
	"node_modules": {},
	"vendor":       {},
	".venv":        {},
	"venv":         {},
	"__pycache__":  {},
	"dist":         {},
	"build":        {},
	"target":       {},
	".next":        {},
	".cache":       {},
	"bin":          {},
	".idea":        {},
	".vscode":      {},
}

func (m *Module) registerWorkspaceGitStatus(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "workspace_git_status",
		Description: "Concurrently inspect all git repositories under a workspace directory (branch, ahead/behind, staged/unstaged/untracked counts, " +
			"dirty status, and latest commit subject). Use dirty_only=true to quickly find repos with uncommitted work.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Workspace Git Status",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleWorkspaceGitStatus)
}

func (m *Module) handleWorkspaceGitStatus(ctx context.Context, _ *mcp.CallToolRequest, in workspaceGitStatusInput) (*mcp.CallToolResult, any, error) {
	root, err := m.guard.ResolveExisting(in.Path)
	if err != nil {
		return mcpkit.Error("invalid path: %v", err), nil, nil
	}
	info, err := os.Stat(root)
	if err != nil {
		return mcpkit.Error("stat path: %v", err), nil, nil
	}
	if !info.IsDir() {
		return mcpkit.Error("path %q is not a directory", in.Path), nil, nil
	}

	maxDepth := in.MaxDepth
	if maxDepth <= 0 {
		maxDepth = defaultWorkspaceDepth
	}
	if maxDepth > maxWorkspaceDepthCap {
		maxDepth = maxWorkspaceDepthCap
	}

	maxRepos := in.MaxRepos
	if maxRepos <= 0 {
		maxRepos = m.cfg.MaxWorkspaceRepos
	}
	if maxRepos <= 0 {
		maxRepos = 100
	}
	if maxRepos > maxWorkspaceReposCap {
		maxRepos = maxWorkspaceReposCap
	}

	type repoJob struct {
		absPath string
		relPath string
		name    string
	}

	var repos []repoJob
	var discover func(dir string, depth int) error
	discover = func(dir string, depth int) error {
		if err := ctx.Err(); err != nil {
			return err
		}

		// If this directory contains .git (directory or worktree/submodule file), record it and stop descending.
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			rel, relErr := filepath.Rel(root, dir)
			if relErr != nil || rel == "." {
				rel = "."
			}
			repos = append(repos, repoJob{
				absPath: dir,
				relPath: filepath.ToSlash(rel),
				name:    filepath.Base(dir),
			})
			return nil
		}

		if depth >= maxDepth {
			return nil
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			name := entry.Name()
			if name == ".git" {
				continue
			}
			if _, skip := skipScanDirs[name]; skip {
				continue
			}
			if err := discover(filepath.Join(dir, name), depth+1); err != nil {
				return err
			}
		}
		return nil
	}

	if err := discover(root, 0); err != nil {
		return mcpkit.Error("discover git repos: %v", err), nil, nil
	}

	sort.Slice(repos, func(i, j int) bool {
		return repos[i].relPath < repos[j].relPath
	})

	totalFound := len(repos)
	truncated := false
	if len(repos) > maxRepos {
		repos = repos[:maxRepos]
		truncated = true
	}

	summaries := make([]repoStatusSummary, len(repos))
	numWorkers := min(max(runtime.NumCPU(), 1), 8)
	if len(repos) < numWorkers {
		numWorkers = len(repos)
	}

	if numWorkers > 0 {
		jobCh := make(chan int, len(repos))
		for i := range repos {
			jobCh <- i
		}
		close(jobCh)

		var wg sync.WaitGroup
		wg.Add(numWorkers)
		for w := 0; w < numWorkers; w++ {
			go func() {
				defer wg.Done()
				for idx := range jobCh {
					if ctx.Err() != nil {
						return
					}
					job := repos[idx]
					summaries[idx] = inspectSingleRepo(ctx, job.absPath, job.relPath, job.name)
				}
			}()
		}
		wg.Wait()
	}

	if err := ctx.Err(); err != nil {
		return mcpkit.Error("workspace_git_status canceled: %v", err), nil, nil
	}

	dirtyCount := 0
	filtered := make([]repoStatusSummary, 0, len(summaries))
	for _, s := range summaries {
		if s.Dirty {
			dirtyCount++
		}
		if in.DirtyOnly && !s.Dirty {
			continue
		}
		filtered = append(filtered, s)
	}

	out := workspaceGitStatusOutput{
		Root:          root,
		TotalRepos:    totalFound,
		DirtyRepos:    dirtyCount,
		ReturnedRepos: len(filtered),
		Truncated:     truncated,
		Repos:         []repoStatusSummary{},
	}
	for _, s := range filtered {
		if !in.Verbose && !s.Dirty && s.Error == "" && s.Ahead == 0 && s.Behind == 0 {
			label := s.RelPath
			if s.Branch != "" {
				label += " [" + s.Branch + "]"
			}
			out.Clean = append(out.Clean, label)
			continue
		}
		out.Repos = append(out.Repos, s)
		if s.EOLOnly {
			out.Hints = append(out.Hints, s.RelPath+": the "+strconv.Itoa(s.UnstagedCount)+" unstaged changes are only line-ending (CRLF/LF) differences; check core.autocrlf / .gitattributes before committing")
		}
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

func inspectSingleRepo(ctx context.Context, absPath, relPath, name string) repoStatusSummary {
	summary := repoStatusSummary{
		Name:    name,
		RelPath: relPath,
	}

	statusOut, statusErr, err := runGit(ctx, absPath, "status", "--porcelain=v2", "--branch")
	if err != nil {
		summary.Error = mcpkit.TruncateEllipsis(strings.TrimSpace(statusErr), 200)
		return summary
	}
	st := parsePorcelainV2(statusOut)
	summary.Branch = st.Branch
	summary.Ahead = st.Ahead
	summary.Behind = st.Behind
	summary.StagedCount = len(st.Staged)
	summary.UnstagedCount = len(st.Unstaged)
	summary.UntrackedCount = len(st.Untracked)
	summary.ConflictCount = len(st.Conflicts)
	summary.Dirty = summary.StagedCount > 0 || summary.UnstagedCount > 0 || summary.UntrackedCount > 0 || summary.ConflictCount > 0

	// Many unstaged files are often just line-ending churn; git diff --quiet
	// with --ignore-cr-at-eol exits 0 when nothing else changed.
	if summary.UnstagedCount >= 20 {
		if _, _, qErr := runGit(ctx, absPath, "diff", "--ignore-cr-at-eol", "--quiet"); qErr == nil {
			summary.EOLOnly = true
		}
	}

	if logOut, _, logErr := runGit(ctx, absPath, "log", "-n", "1", "--format=%s"); logErr == nil {
		summary.HeadSubject = mcpkit.TruncateEllipsis(strings.TrimSpace(logOut), 160)
	}
	return summary
}
