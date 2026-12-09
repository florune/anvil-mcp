package search

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/textdiff"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxReplaceFilesCap  = 200
	maxDiffLineBytes    = 240
	maxPerFileDiffBytes = 4096
)

type batchReplaceInput struct {
	Path          string `json:"path" jsonschema:"File or directory path inside allowed roots to refactor"`
	Find          string `json:"find" jsonschema:"Literal text or regular expression pattern to match"`
	Replace       string `json:"replace" jsonschema:"Replacement text (supports $1 capture groups when regex is true)"`
	Regex         bool   `json:"regex,omitempty" jsonschema:"Treat find as a regular expression (default false)"`
	CaseSensitive *bool  `json:"case_sensitive,omitempty" jsonschema:"Case-sensitive matching (defaults to true for safer refactoring)"`
	Glob          string `json:"glob,omitempty" jsonschema:"Comma-separated filename glob filter (e.g. *.go, *.yaml,*.yml)"`
	DryRun        *bool  `json:"dry_run,omitempty" jsonschema:"Preview per-file unified diffs without writing to disk (defaults to true; explicitly pass false to apply)"`
	MaxFiles      int    `json:"max_files,omitempty" jsonschema:"Maximum matched files allowed for live apply or preview (default from config, max 200)"`
}

type replaceFileChange struct {
	File         string `json:"file"`
	Replacements int    `json:"replacements"`
	Diff         string `json:"diff"`
}

type batchReplaceOutput struct {
	Root              string              `json:"root"`
	Find              string              `json:"find"`
	Replace           string              `json:"replace"`
	Regex             bool                `json:"regex"`
	CaseSensitive     bool                `json:"case_sensitive"`
	DryRun            bool                `json:"dry_run"`
	Applied           bool                `json:"applied"`
	FilesScanned      int                 `json:"files_scanned"`
	FilesMatched      int                 `json:"files_matched"`
	TotalReplacements int                 `json:"total_replacements"`
	Truncated         bool                `json:"truncated"`
	Changes           []replaceFileChange `json:"changes"`
}

func (m *Module) registerBatchReplace(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "batch_replace",
		Description: "Safely find and replace text or regex across multiple files with per-file unified diff previews, " +
			"CRLF/LF preservation, symlink skipping, and atomic writes. Defaults to dry_run=true and case_sensitive=true; " +
			"explicitly pass dry_run=false after reviewing the preview to apply changes.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Safe Batch Replace",
			ReadOnlyHint:    false,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  false,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleBatchReplace)
}

func (m *Module) handleBatchReplace(ctx context.Context, _ *mcp.CallToolRequest, in batchReplaceInput) (*mcp.CallToolResult, any, error) {
	if in.Find == "" {
		return mcpkit.Error("find must not be empty"), nil, nil
	}

	// Reject direct symlink targets (never mutate symlinks during batch replace).
	if absRaw, absErr := filepath.Abs(in.Path); absErr == nil {
		if linfo, lerr := os.Lstat(filepath.Clean(absRaw)); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
			return mcpkit.Error("batch_replace refuses to operate on symlink %q", in.Path), nil, nil
		}
	}

	resolved, err := m.guard.ResolveExisting(in.Path)
	if err != nil {
		return mcpkit.Error("invalid path: %v", err), nil, nil
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return mcpkit.Error("stat path: %v", err), nil, nil
	}

	globs, err := parseGlobPatterns(in.Glob)
	if err != nil {
		return mcpkit.Error("%v", err), nil, nil
	}

	caseSensitive := true
	if in.CaseSensitive != nil {
		caseSensitive = *in.CaseSensitive
	}

	dryRun := true
	if in.DryRun != nil {
		dryRun = *in.DryRun
	}

	maxFiles := in.MaxFiles
	if maxFiles <= 0 {
		maxFiles = m.cfg.MaxReplaceFiles
	}
	if maxFiles <= 0 {
		maxFiles = 100
	}
	if maxFiles > maxReplaceFilesCap {
		maxFiles = maxReplaceFilesCap
	}

	replacer, err := compileReplacer(in.Find, in.Replace, in.Regex, caseSensitive)
	if err != nil {
		return mcpkit.Error("invalid regex pattern %q: %v", in.Find, err), nil, nil
	}

	type replaceJob struct {
		absPath string
		relPath string
	}

	var jobs []replaceJob
	if !info.IsDir() {
		base := filepath.Base(resolved)
		if matchGlobs(base, base, globs) {
			jobs = append(jobs, replaceJob{absPath: resolved, relPath: base})
		}
	} else {
		walkErr := filepath.WalkDir(resolved, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if p == resolved {
				return nil
			}

			// Skip ALL symlinks during batch_replace (both files and directories).
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}

			if d.IsDir() {
				if isIgnoredDir(d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}

			rel, relErr := filepath.Rel(resolved, p)
			if relErr != nil {
				rel = d.Name()
			}
			relSlash := filepath.ToSlash(rel)
			if !matchGlobs(d.Name(), relSlash, globs) {
				return nil
			}
			jobs = append(jobs, replaceJob{absPath: p, relPath: relSlash})
			return nil
		})
		if walkErr != nil {
			return mcpkit.Error("walk %q: %v", in.Path, walkErr), nil, nil
		}
	}

	sort.Slice(jobs, func(i, j int) bool {
		return jobs[i].relPath < jobs[j].relPath
	})

	type pendingChange struct {
		absPath      string
		relPath      string
		perm         os.FileMode
		newBytes     []byte
		replacements int
		diff         string
	}

	results := make([]*pendingChange, len(jobs))
	scannedFlags := make([]bool, len(jobs))

	numWorkers := min(max(runtime.NumCPU(), 1), 8)
	if len(jobs) < numWorkers {
		numWorkers = len(jobs)
	}

	if numWorkers > 0 {
		jobCh := make(chan int, len(jobs))
		for i := range jobs {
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
					job := jobs[idx]
					origBytes, st, readErr := m.readFileLimited(job.absPath)
					if readErr != nil || isBinaryContent(origBytes) {
						continue
					}
					scannedFlags[idx] = true

					hadCRLF := bytes.Contains(origBytes, []byte("\r\n"))
					normBefore := strings.ReplaceAll(string(origBytes), "\r\n", "\n")
					normAfter, count := replacer(normBefore)
					if count == 0 || normAfter == normBefore {
						continue
					}

					finalStr := normAfter
					if hadCRLF {
						finalStr = strings.ReplaceAll(normAfter, "\n", "\r\n")
					}

					diff := buildUnifiedDiff(job.relPath, normBefore, normAfter)
					if len(diff) > maxPerFileDiffBytes {
						diff = mcpkit.TruncateEllipsis(diff, maxPerFileDiffBytes)
					}

					results[idx] = &pendingChange{
						absPath:      job.absPath,
						relPath:      job.relPath,
						perm:         st.Mode().Perm(),
						newBytes:     []byte(finalStr),
						replacements: count,
						diff:         diff,
					}
				}
			}()
		}
		wg.Wait()
	}

	if err := ctx.Err(); err != nil {
		return mcpkit.Error("batch_replace canceled: %v", err), nil, nil
	}

	filesScanned := 0
	var matched []*pendingChange
	totalReplacements := 0
	for i, ch := range results {
		if scannedFlags[i] {
			filesScanned++
		}
		if ch != nil {
			matched = append(matched, ch)
			totalReplacements += ch.replacements
		}
	}

	// Safety guardrail: refuse live apply if matched files exceed max_files (no partial refactors).
	if !dryRun && len(matched) > maxFiles {
		return mcpkit.Error(
			"batch_replace matched %d files which exceeds max_files (%d); narrow path/glob or increase max_files before applying (no files were modified)",
			len(matched), maxFiles,
		), nil, nil
	}

	applied := false
	if !dryRun && len(matched) > 0 {
		for _, ch := range matched {
			safeWritePath, wErr := m.guard.ResolveForWrite(ch.absPath)
			if wErr != nil {
				return mcpkit.Error("write path check failed for %q: %v", ch.relPath, wErr), nil, nil
			}
			if wErr := atomicWriteFile(safeWritePath, ch.newBytes, ch.perm); wErr != nil {
				return mcpkit.Error("write failed for %q: %v", ch.relPath, wErr), nil, nil
			}
		}
		applied = true
	}

	truncated := false
	displayMatched := matched
	if len(displayMatched) > maxFiles {
		displayMatched = displayMatched[:maxFiles]
		truncated = true
	}

	changes := make([]replaceFileChange, 0, len(displayMatched))
	for _, ch := range displayMatched {
		changes = append(changes, replaceFileChange{
			File:         ch.relPath,
			Replacements: ch.replacements,
			Diff:         ch.diff,
		})
	}

	out := batchReplaceOutput{
		Root:              resolved,
		Find:              in.Find,
		Replace:           in.Replace,
		Regex:             in.Regex,
		CaseSensitive:     caseSensitive,
		DryRun:            dryRun,
		Applied:           applied,
		FilesScanned:      filesScanned,
		FilesMatched:      len(matched),
		TotalReplacements: totalReplacements,
		Truncated:         truncated,
		Changes:           changes,
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

func compileReplacer(find, replace string, isRegex, caseSensitive bool) (func(string) (string, int), error) {
	normFind := strings.ReplaceAll(find, "\r\n", "\n")
	normReplace := strings.ReplaceAll(replace, "\r\n", "\n")

	if isRegex {
		pat := normFind
		if !caseSensitive {
			pat = "(?i)" + pat
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, err
		}
		return func(src string) (string, int) {
			matches := re.FindAllStringIndex(src, -1)
			if len(matches) == 0 {
				return src, 0
			}
			return re.ReplaceAllString(src, normReplace), len(matches)
		}, nil
	}

	if caseSensitive {
		return func(src string) (string, int) {
			count := strings.Count(src, normFind)
			if count == 0 {
				return src, 0
			}
			return strings.ReplaceAll(src, normFind, normReplace), count
		}, nil
	}

	// Literal case-insensitive replacement using ReplaceAllStringFunc so '$' in replace is never expanded.
	re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(normFind))
	if err != nil {
		return nil, err
	}
	return func(src string) (string, int) {
		count := 0
		updated := re.ReplaceAllStringFunc(src, func(string) string {
			count++
			return normReplace
		})
		return updated, count
	}, nil
}

func buildUnifiedDiff(name, before, after string) string {
	return textdiff.Unified(name, before, after)
}
