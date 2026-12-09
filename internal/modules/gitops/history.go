package gitops

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/florune/anvil-mcp/internal/mcpkit"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultFileDiffBudget = 6000
	maxLogCountCap        = 200
	maxBlameLines         = 400
)

// openRepo resolves path (a repository, or any file/directory inside one; the
// workspace root when empty) to the repository root and the path relative to it.
func (m *Module) openRepo(ctx context.Context, path string) (root, rel string, res *mcp.CallToolResult) {
	if strings.TrimSpace(path) == "" {
		path = m.guard.Base()
	}
	resolved, err := m.guard.ResolveExisting(path)
	if err != nil {
		return "", "", mcpkit.ErrorWithHints(err.Error())
	}
	dir := resolved
	if st, err := os.Stat(resolved); err == nil && !st.IsDir() {
		dir = filepath.Dir(resolved)
	}
	top, stderr, err := runGit(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", mcpkit.ErrorWithHints(fmt.Sprintf("%s is not inside a git repository: %s", resolved, strings.TrimSpace(stderr)),
			"pass the repository directory (or a file inside it) as path")
	}
	root, err = m.guard.ResolveExisting(strings.TrimSpace(top))
	if err != nil {
		return "", "", mcpkit.ErrorWithHints("repository root is outside allowed roots: " + err.Error())
	}
	if r, err := filepath.Rel(root, resolved); err == nil && r != "." {
		rel = filepath.ToSlash(r)
	}
	return root, rel, nil
}

func pathspecs(rel string, extra []string) []string {
	var ps []string
	for _, p := range extra {
		if p = strings.TrimSpace(p); p != "" {
			ps = append(ps, filepath.ToSlash(p))
		}
	}
	if len(ps) == 0 && rel != "" {
		ps = []string{rel}
	}
	return ps
}

func clampInt(v, def, lo, hi int) int {
	if v <= 0 {
		v = def
	}
	return min(max(v, lo), hi)
}

// ---------- git_diff ----------

type gitDiffInput struct {
	Path             string   `json:"path,omitempty" jsonschema:"Repository directory, or a file/directory inside it to limit the diff to (default: workspace root)"`
	Paths            []string `json:"paths,omitempty" jsonschema:"Limit to these paths (relative to the repository root)"`
	Staged           bool     `json:"staged,omitempty" jsonschema:"Show staged changes (git diff --cached) instead of unstaged ones"`
	BaseRef          string   `json:"base_ref,omitempty" jsonschema:"Compare BASE_REF...HEAD (e.g. main, origin/main) instead of the working tree"`
	ContextLines     int      `json:"context_lines,omitempty" jsonschema:"Unchanged lines around each change (default 3, max 20)"`
	IgnoreWhitespace bool     `json:"ignore_whitespace,omitempty" jsonschema:"Ignore whitespace-only changes"`
	StatOnly         bool     `json:"stat_only,omitempty" jsonschema:"Only list changed files with added/removed line counts"`
	MaxBytesPerFile  int      `json:"max_bytes_per_file,omitempty" jsonschema:"Patch bytes shown per file before it is cut (default 6000)"`
}

func (m *Module) registerHistoryTools(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "git_diff",
		Description: "Use instead of `git diff` in a shell. Shows unstaged, staged (staged: true) or branch (base_ref: main) changes as a per-file summary " +
			"plus patches with a per-file size budget, so one huge file cannot flood the context. Flags files whose only change is CRLF/LF " +
			"and mentions untracked files the diff does not include. Example: {path: \"src/app.ts\"} or {base_ref: \"origin/main\", stat_only: true}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Git Diff",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleGitDiff)
	mcp.AddTool(s, &mcp.Tool{
		Name: "git_log",
		Description: "Use instead of `git log` in a shell. Commit history filtered by path, author, date range, message text or revision range, " +
			"optionally with the files each commit changed. Example: {path: \"src/auth\", since: \"2 weeks ago\", with_files: true}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Git Log",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleGitLog)
	mcp.AddTool(s, &mcp.Tool{
		Name: "git_blame",
		Description: "Use instead of `git blame`. Who last changed each line of a file range and in which commit, with consecutive lines from the same commit merged. " +
			"Example: {path: \"src/login.ts\", start_line: 40, end_line: 80}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Git Blame",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleGitBlame)
	mcp.AddTool(s, &mcp.Tool{
		Name: "git_show",
		Description: "Use instead of `git show`. One commit's hash, author, date, full message, changed files and (optionally budgeted) patch. " +
			"Example: {commit: \"a1b2c3d\"} or {commit: \"HEAD~2\", stat_only: true}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Git Show",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleGitShow)
}

type fileStat struct {
	path    string
	added   string
	removed string
}

func parseNumstat(raw string) []fileStat {
	var out []fileStat
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		out = append(out, fileStat{added: parts[0], removed: parts[1], path: parts[2]})
	}
	return out
}

func (m *Module) handleGitDiff(ctx context.Context, _ *mcp.CallToolRequest, in gitDiffInput) (*mcp.CallToolResult, any, error) {
	root, rel, res := m.openRepo(ctx, in.Path)
	if res != nil {
		return res, nil, nil
	}
	ctxLines := in.ContextLines
	if ctxLines <= 0 {
		ctxLines = 3
	}
	ctxLines = min(ctxLines, 20)
	budget := in.MaxBytesPerFile
	if budget <= 0 {
		budget = defaultFileDiffBudget
	}

	base := []string{"diff", "--no-color", "--no-ext-diff"}
	switch {
	case in.BaseRef != "":
		base = append(base, in.BaseRef+"...HEAD")
	case in.Staged:
		base = append(base, "--cached")
	}
	if in.IgnoreWhitespace {
		base = append(base, "--ignore-all-space")
	}
	specs := pathspecs(rel, in.Paths)
	withSpecs := func(args ...string) []string {
		a := append(append([]string(nil), base...), args...)
		if len(specs) > 0 {
			a = append(append(a, "--"), specs...)
		}
		return a
	}

	numOut, stderr, err := runGit(ctx, root, withSpecs("--numstat")...)
	if err != nil {
		return mcpkit.ErrorWithHints("git diff failed: "+strings.TrimSpace(stderr), "check base_ref exists (git_log, or `git branch -a`)"), nil, nil
	}
	stats := parseNumstat(numOut)
	eolOnly := map[string]bool{}
	if len(stats) > 0 && !in.IgnoreWhitespace {
		if ignOut, _, err := runGit(ctx, root, withSpecs("--numstat", "--ignore-cr-at-eol")...); err == nil {
			still := map[string]bool{}
			for _, st := range parseNumstat(ignOut) {
				if st.added != "0" || st.removed != "0" {
					still[st.path] = true
				}
			}
			for _, st := range stats {
				if !still[st.path] && st.added != "-" {
					eolOnly[st.path] = true
				}
			}
		}
	}

	var b strings.Builder
	what := "unstaged changes (working tree vs index)"
	switch {
	case in.BaseRef != "":
		what = "changes on HEAD since it diverged from " + in.BaseRef
	case in.Staged:
		what = "staged changes (index vs HEAD)"
	}
	fmt.Fprintf(&b, "repo %s | %s | %d file(s)\n", root, what, len(stats))
	for _, st := range stats {
		note := ""
		if st.added == "-" {
			note = " (binary)"
		} else if eolOnly[st.path] {
			note = " (line endings only)"
		}
		fmt.Fprintf(&b, "  +%s -%s  %s%s\n", st.added, st.removed, st.path, note)
	}
	if len(stats) == 0 {
		b.WriteString("(no changes)\n")
		if !in.Staged && in.BaseRef == "" {
			if staged, _, err := runGit(ctx, root, "diff", "--cached", "--name-only"); err == nil && strings.TrimSpace(staged) != "" {
				b.WriteString("[note] there are staged changes; use staged: true to see them\n")
			}
		}
	}
	if !in.Staged && in.BaseRef == "" {
		args := []string{"ls-files", "--others", "--exclude-standard"}
		if len(specs) > 0 {
			args = append(append(args, "--"), specs...)
		}
		if untracked, _, err := runGit(ctx, root, args...); err == nil {
			if files := strings.Fields(untracked); len(files) > 0 {
				shown := files
				if len(shown) > 10 {
					shown = shown[:10]
				}
				fmt.Fprintf(&b, "[note] %d untracked file(s) are not part of the diff: %s", len(files), strings.Join(shown, ", "))
				if len(files) > len(shown) {
					b.WriteString(", ...")
				}
				b.WriteString(" (read them with file_read)\n")
			}
		}
	}
	if len(eolOnly) > 0 {
		fmt.Fprintf(&b, "[note] %d file(s) differ only in CRLF/LF line endings; their patches are omitted\n", len(eolOnly))
	}

	if !in.StatOnly && len(stats) > 0 {
		patch, stderr, err := runGit(ctx, root, withSpecs(fmt.Sprintf("-U%d", ctxLines))...)
		if err != nil {
			return mcpkit.ErrorWithHints("git diff failed: " + strings.TrimSpace(stderr)), nil, nil
		}
		b.WriteString(budgetPatches(patch, budget, eolOnly))
	}
	return mcpkit.Text(b.String(), m.maxOutputBytes()), nil, nil
}

// budgetPatches splits a multi-file patch at "diff --git" headers and cuts
// each file's patch to budget bytes, skipping files in skip.
func budgetPatches(patch string, budget int, skip map[string]bool) string {
	var b strings.Builder
	chunks := strings.Split("\n"+patch, "\ndiff --git ")
	for _, c := range chunks[1:] {
		c = "diff --git " + c
		file := patchFile(c)
		if skip[file] {
			continue
		}
		if len(c) > budget {
			cut := c[:budget]
			if i := strings.LastIndexByte(cut, '\n'); i > 0 {
				cut = cut[:i]
			}
			fmt.Fprintf(&b, "%s\n[... %d more bytes of this file's patch omitted; request it alone with paths: [%q] and a larger max_bytes_per_file]\n",
				cut, len(c)-len(cut), file)
			continue
		}
		b.WriteString(strings.TrimRight(c, "\n"))
		b.WriteByte('\n')
	}
	return b.String()
}

// patchFile extracts the b/ path from a "diff --git a/x b/x" header.
func patchFile(chunk string) string {
	first := chunk
	if i := strings.IndexByte(chunk, '\n'); i >= 0 {
		first = chunk[:i]
	}
	if i := strings.LastIndex(first, " b/"); i >= 0 {
		return strings.Trim(first[i+3:], `"`)
	}
	return ""
}

// ---------- git_log ----------

type gitLogInput struct {
	Path      string   `json:"path,omitempty" jsonschema:"Repository, or a file/directory inside it to show only commits touching it (default: workspace root)"`
	Paths     []string `json:"paths,omitempty" jsonschema:"Only commits touching these paths (relative to the repository root)"`
	MaxCount  int      `json:"max_count,omitempty" jsonschema:"Maximum commits (default 20, max 200)"`
	Since     string   `json:"since,omitempty" jsonschema:"Only commits after this date: 2026-11-01, '2 weeks ago', 'yesterday'"`
	Until     string   `json:"until,omitempty" jsonschema:"Only commits before this date"`
	Author    string   `json:"author,omitempty" jsonschema:"Only commits whose author name/email contains this text"`
	Grep      string   `json:"grep,omitempty" jsonschema:"Only commits whose message matches this text (case-insensitive regex)"`
	Range     string   `json:"range,omitempty" jsonschema:"Revision range such as main..HEAD or v1.2.0..v1.3.0 (default: HEAD)"`
	WithFiles bool     `json:"with_files,omitempty" jsonschema:"Include the files each commit changed (A/M/D/R)"`
}

type logCommit struct {
	Hash    string   `json:"hash"`
	Date    string   `json:"date"`
	Author  string   `json:"author"`
	Subject string   `json:"subject"`
	Files   []string `json:"files,omitempty"`
}

type gitLogOutput struct {
	Repo    string      `json:"repo"`
	Count   int         `json:"count"`
	More    bool        `json:"more,omitempty"`
	Commits []logCommit `json:"commits"`
	Hints   []string    `json:"hints,omitempty"`
}

func (m *Module) handleGitLog(ctx context.Context, _ *mcp.CallToolRequest, in gitLogInput) (*mcp.CallToolResult, any, error) {
	root, rel, res := m.openRepo(ctx, in.Path)
	if res != nil {
		return res, nil, nil
	}
	n := clampInt(in.MaxCount, 20, 1, maxLogCountCap)
	args := []string{"log", "--no-color", fmt.Sprintf("-n%d", n+1), "--date=format:%Y-%m-%d %H:%M",
		"--pretty=format:%x1e%h%x1f%ad%x1f%an%x1f%s"}
	if in.WithFiles {
		args = append(args, "--name-status")
	}
	if in.Since != "" {
		args = append(args, "--since="+in.Since)
	}
	if in.Until != "" {
		args = append(args, "--until="+in.Until)
	}
	if in.Author != "" {
		args = append(args, "--author="+in.Author)
	}
	if in.Grep != "" {
		args = append(args, "-i", "--grep="+in.Grep)
	}
	if in.Range != "" {
		args = append(args, in.Range)
	}
	if specs := pathspecs(rel, in.Paths); len(specs) > 0 {
		args = append(append(args, "--"), specs...)
	}
	raw, stderr, err := runGit(ctx, root, args...)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if strings.Contains(msg, "does not have any commits") {
			return mcpkit.JSON(gitLogOutput{Repo: root, Commits: []logCommit{}, Hints: []string{"the repository has no commits yet"}}, m.maxOutputBytes()), nil, nil
		}
		return mcpkit.ErrorWithHints("git log failed: "+msg, "check range/since/until syntax"), nil, nil
	}
	out := gitLogOutput{Repo: root, Commits: []logCommit{}}
	for _, rec := range strings.Split(raw, "\x1e") {
		rec = strings.Trim(rec, "\n")
		if rec == "" {
			continue
		}
		lines := strings.Split(rec, "\n")
		f := strings.SplitN(lines[0], "\x1f", 4)
		if len(f) != 4 {
			continue
		}
		c := logCommit{Hash: f[0], Date: f[1], Author: f[2], Subject: mcpkit.TruncateEllipsis(f[3], 200)}
		for _, l := range lines[1:] {
			if l = strings.TrimSpace(l); l != "" {
				c.Files = append(c.Files, strings.Join(strings.Fields(l), " "))
			}
		}
		out.Commits = append(out.Commits, c)
	}
	if len(out.Commits) > n {
		out.Commits = out.Commits[:n]
		out.More = true
		out.Hints = append(out.Hints, "more commits exist; raise max_count or narrow with since/until/paths")
	}
	out.Count = len(out.Commits)
	if out.Count == 0 {
		out.Hints = append(out.Hints, "no commits matched; loosen the filters (author is a substring match, grep is a regex, since accepts '2 weeks ago')")
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

// ---------- git_blame ----------

type gitBlameInput struct {
	Path      string `json:"path" jsonschema:"File to blame"`
	StartLine int    `json:"start_line,omitempty" jsonschema:"First line (default 1)"`
	EndLine   int    `json:"end_line,omitempty" jsonschema:"Last line (default start_line + 199)"`
	Rev       string `json:"rev,omitempty" jsonschema:"Blame as of this revision (default: working tree)"`
}

type blameRange struct {
	Lines   string   `json:"lines"`
	Commit  string   `json:"commit"`
	Author  string   `json:"author"`
	Date    string   `json:"date"`
	Summary string   `json:"summary"`
	Code    []string `json:"code"`
}

type gitBlameOutput struct {
	File   string       `json:"file"`
	Ranges []blameRange `json:"ranges"`
}

func (m *Module) handleGitBlame(ctx context.Context, _ *mcp.CallToolRequest, in gitBlameInput) (*mcp.CallToolResult, any, error) {
	if strings.TrimSpace(in.Path) == "" {
		return mcpkit.ErrorWithHints("path is required", "pass the file to blame"), nil, nil
	}
	root, rel, res := m.openRepo(ctx, in.Path)
	if res != nil {
		return res, nil, nil
	}
	if rel == "" {
		return mcpkit.ErrorWithHints("path must be a file inside the repository"), nil, nil
	}
	start := max(in.StartLine, 1)
	end := in.EndLine
	if end <= 0 || end < start {
		end = start + 199
	}
	end = min(end, start+maxBlameLines-1)
	args := []string{"blame", "--porcelain", "-L", fmt.Sprintf("%d,%d", start, end)}
	if in.Rev != "" {
		args = append(args, in.Rev)
	}
	args = append(args, "--", rel)
	raw, stderr, err := runGit(ctx, root, args...)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		hint := ""
		if strings.Contains(msg, "has only") {
			hint = "the range is past the end of the file; use file_read to see its length"
		} else if strings.Contains(msg, "no such path") {
			hint = "the file is not committed yet, so there is no history to blame"
		}
		return mcpkit.ErrorWithHints("git blame failed: "+msg, hint), nil, nil
	}

	type meta struct{ author, date, summary string }
	metas := map[string]*meta{}
	out := gitBlameOutput{File: rel, Ranges: []blameRange{}}
	var curSHA string
	var curLine int
	lines := strings.Split(raw, "\n")
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if l == "" {
			continue
		}
		if strings.HasPrefix(l, "\t") {
			md := metas[curSHA]
			code := mcpkit.TruncateEllipsis(l[1:], 200)
			short := curSHA
			if len(short) > 8 {
				short = short[:8]
			}
			if strings.Trim(curSHA, "0") == "" {
				short = "uncommitted"
			}
			if k := len(out.Ranges) - 1; k >= 0 && out.Ranges[k].Commit == short && rangeEnd(out.Ranges[k].Lines) == curLine-1 {
				out.Ranges[k].Lines = rangeStart(out.Ranges[k].Lines) + "-" + strconv.Itoa(curLine)
				out.Ranges[k].Code = append(out.Ranges[k].Code, code)
				continue
			}
			br := blameRange{Lines: strconv.Itoa(curLine), Commit: short, Code: []string{code}}
			if md != nil {
				br.Author, br.Date, br.Summary = md.author, md.date, md.summary
			}
			out.Ranges = append(out.Ranges, br)
			continue
		}
		f := strings.Fields(l)
		if len(f) >= 3 && len(f[0]) == 40 && isHex(f[0]) {
			curSHA = f[0]
			curLine, _ = strconv.Atoi(f[2])
			if metas[curSHA] == nil {
				metas[curSHA] = &meta{}
			}
			continue
		}
		md := metas[curSHA]
		if md == nil {
			continue
		}
		switch {
		case strings.HasPrefix(l, "author "):
			md.author = strings.TrimPrefix(l, "author ")
		case strings.HasPrefix(l, "author-time "):
			if ts, err := strconv.ParseInt(strings.TrimPrefix(l, "author-time "), 10, 64); err == nil {
				md.date = unixDate(ts)
			}
		case strings.HasPrefix(l, "summary "):
			md.summary = mcpkit.TruncateEllipsis(strings.TrimPrefix(l, "summary "), 160)
		}
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

func rangeStart(r string) string {
	if i := strings.IndexByte(r, '-'); i >= 0 {
		return r[:i]
	}
	return r
}

func rangeEnd(r string) int {
	s := r
	if i := strings.IndexByte(r, '-'); i >= 0 {
		s = r[i+1:]
	}
	n, _ := strconv.Atoi(s)
	return n
}

func isHex(s string) bool {
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

// ---------- git_show ----------

type gitShowInput struct {
	Path            string   `json:"path,omitempty" jsonschema:"Repository directory (default: workspace root)"`
	Commit          string   `json:"commit,omitempty" jsonschema:"Commit, tag or ref (default HEAD)"`
	Paths           []string `json:"paths,omitempty" jsonschema:"Limit the patch to these paths"`
	StatOnly        bool     `json:"stat_only,omitempty" jsonschema:"Only the message and changed files, no patch"`
	MaxBytesPerFile int      `json:"max_bytes_per_file,omitempty" jsonschema:"Patch bytes shown per file (default 6000)"`
}

func (m *Module) handleGitShow(ctx context.Context, _ *mcp.CallToolRequest, in gitShowInput) (*mcp.CallToolResult, any, error) {
	root, _, res := m.openRepo(ctx, in.Path)
	if res != nil {
		return res, nil, nil
	}
	commit := strings.TrimSpace(in.Commit)
	if commit == "" {
		commit = "HEAD"
	}
	if strings.HasPrefix(commit, "-") {
		return mcpkit.ErrorWithHints("invalid commit"), nil, nil
	}
	header, stderr, err := runGit(ctx, root, "show", "-s", "--no-color", "--date=format:%Y-%m-%d %H:%M",
		"--format=commit %H%nauthor %an <%ae>%ndate   %ad%nparents %p%n%n%B", commit)
	if err != nil {
		return mcpkit.ErrorWithHints("git show failed: "+strings.TrimSpace(stderr), "list commits with git_log"), nil, nil
	}
	specs := pathspecs("", in.Paths)
	withSpecs := func(args ...string) []string {
		a := append([]string{"show", "--no-color", "--no-ext-diff", "--format="}, args...)
		a = append(a, commit)
		if len(specs) > 0 {
			a = append(append(a, "--"), specs...)
		}
		return a
	}
	numOut, _, _ := runGit(ctx, root, withSpecs("--numstat")...)
	stats := parseNumstat(numOut)
	var b strings.Builder
	b.WriteString(strings.TrimRight(header, "\n"))
	fmt.Fprintf(&b, "\n\n%d file(s) changed\n", len(stats))
	for _, st := range stats {
		fmt.Fprintf(&b, "  +%s -%s  %s\n", st.added, st.removed, st.path)
	}
	if !in.StatOnly && len(stats) > 0 {
		patch, _, err := runGit(ctx, root, withSpecs("-U3")...)
		if err == nil {
			budget := in.MaxBytesPerFile
			if budget <= 0 {
				budget = defaultFileDiffBudget
			}
			b.WriteString(budgetPatches(patch, budget, nil))
		}
	}
	return mcpkit.Text(b.String(), m.maxOutputBytes()), nil, nil
}

func unixDate(ts int64) string {
	return time.Unix(ts, 0).Format("2006-01-02 15:04")
}
