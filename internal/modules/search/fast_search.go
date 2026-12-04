package search

import (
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

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxSearchHitsCap   = 500
	maxContextLinesCap = 10
	maxSearchLineBytes = 240
)

type fastSearchInput struct {
	Path          string `json:"path" jsonschema:"File or directory path inside allowed roots to search"`
	Query         string `json:"query" jsonschema:"Literal text or regular expression pattern to search for"`
	Regex         bool   `json:"regex,omitempty" jsonschema:"Treat query as a regular expression (default false)"`
	CaseSensitive bool   `json:"case_sensitive,omitempty" jsonschema:"Match case sensitively (default false, case-insensitive)"`
	Glob          string `json:"glob,omitempty" jsonschema:"Comma-separated filename glob filter (e.g. *.go, *.ts,*.vue)"`
	ContextLines  *int   `json:"context_lines,omitempty" jsonschema:"Lines of context before and after each match (defaults to config; pass 0 for no context, max 10)"`
	MaxHits       int    `json:"max_hits,omitempty" jsonschema:"Maximum matching lines to return (default from config, max 500)"`
}

type searchHit struct {
	File   string   `json:"file"`
	Line   int      `json:"line"`
	Text   string   `json:"text"`
	Before []string `json:"before,omitempty"`
	After  []string `json:"after,omitempty"`
}

type fastSearchOutput struct {
	Root          string      `json:"root"`
	Query         string      `json:"query"`
	Regex         bool        `json:"regex"`
	CaseSensitive bool        `json:"case_sensitive"`
	FilesScanned  int         `json:"files_scanned"`
	MatchedFiles  int         `json:"matched_files"`
	TotalHits     int         `json:"total_hits"`
	Truncated     bool        `json:"truncated"`
	Hits          []searchHit `json:"hits"`
}

func (m *Module) registerFastSearch(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "fast_search",
		Description: "Prefer this over PowerShell Select-String, findstr, or grep for fast concurrent text and regex search " +
			"with zero shell-escaping issues. Automatically skips .git, node_modules, vendor, build artifacts, binary files, " +
			"and truncates long minified lines safely.",
		Annotations: mcpkit.ReadOnlyAnnotations("Fast Concurrent Search"),
	}, m.handleFastSearch)
}

func (m *Module) handleFastSearch(ctx context.Context, _ *mcp.CallToolRequest, in fastSearchInput) (*mcp.CallToolResult, any, error) {
	if in.Query == "" {
		return mcpkit.Error("query must not be empty"), nil, nil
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

	ctxLines := m.cfg.DefaultContextLines
	if in.ContextLines != nil {
		ctxLines = *in.ContextLines
	}
	if ctxLines < 0 {
		ctxLines = 0
	}
	if ctxLines > maxContextLinesCap {
		ctxLines = maxContextLinesCap
	}

	maxHits := in.MaxHits
	if maxHits <= 0 {
		maxHits = m.cfg.MaxMatches
	}
	if maxHits <= 0 {
		maxHits = 100
	}
	if maxHits > maxSearchHitsCap {
		maxHits = maxSearchHitsCap
	}

	matcher, err := compileLineMatcher(in.Query, in.Regex, in.CaseSensitive)
	if err != nil {
		return mcpkit.Error("invalid regex pattern %q: %v", in.Query, err), nil, nil
	}

	type searchJob struct {
		absPath string
		relPath string
	}

	var jobs []searchJob
	if !info.IsDir() {
		base := filepath.Base(resolved)
		if matchGlobs(base, base, globs) {
			jobs = append(jobs, searchJob{absPath: resolved, relPath: base})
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

			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				safe, symErr := m.guard.ResolveExisting(p)
				if symErr != nil {
					return nil
				}
				st, stErr := os.Stat(safe)
				if stErr != nil || st.IsDir() {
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
				jobs = append(jobs, searchJob{absPath: safe, relPath: relSlash})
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
			jobs = append(jobs, searchJob{absPath: p, relPath: relSlash})
			return nil
		})
		if walkErr != nil {
			return mcpkit.Error("walk %q: %v", in.Path, walkErr), nil, nil
		}
	}

	sort.Slice(jobs, func(i, j int) bool {
		return jobs[i].relPath < jobs[j].relPath
	})

	perFileHits := make([][]searchHit, len(jobs))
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
					data, _, readErr := m.readFileLimited(job.absPath)
					if readErr != nil || isBinaryContent(data) {
						continue
					}
					scannedFlags[idx] = true
					perFileHits[idx] = searchFileLines(job.relPath, data, matcher, ctxLines)
				}
			}()
		}
		wg.Wait()
	}

	if err := ctx.Err(); err != nil {
		return mcpkit.Error("search canceled: %v", err), nil, nil
	}

	filesScanned := 0
	matchedFiles := 0
	totalHits := 0
	truncated := false
	hits := make([]searchHit, 0, min(maxHits, 64))

	for i, fileHits := range perFileHits {
		if scannedFlags[i] {
			filesScanned++
		}
		if len(fileHits) > 0 {
			matchedFiles++
		}
		for _, h := range fileHits {
			totalHits++
			if len(hits) < maxHits {
				hits = append(hits, h)
			} else {
				truncated = true
			}
		}
	}

	out := fastSearchOutput{
		Root:          resolved,
		Query:         in.Query,
		Regex:         in.Regex,
		CaseSensitive: in.CaseSensitive,
		FilesScanned:  filesScanned,
		MatchedFiles:  matchedFiles,
		TotalHits:     totalHits,
		Truncated:     truncated,
		Hits:          hits,
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

func compileLineMatcher(query string, isRegex, caseSensitive bool) (func(string) bool, error) {
	if isRegex {
		pat := query
		if !caseSensitive {
			pat = "(?i)" + pat
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, err
		}
		return re.MatchString, nil
	}

	if caseSensitive {
		return func(line string) bool {
			return strings.Contains(line, query)
		}, nil
	}

	needle := strings.ToLower(query)
	return func(line string) bool {
		return strings.Contains(strings.ToLower(line), needle)
	}, nil
}

func searchFileLines(relPath string, data []byte, match func(string) bool, ctxLines int) []searchHit {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")

	var hits []searchHit
	for i, line := range lines {
		if !match(line) {
			continue
		}
		h := searchHit{
			File: relPath,
			Line: i + 1,
			Text: mcpkit.TruncateEllipsis(line, maxSearchLineBytes),
		}
		if ctxLines > 0 {
			start := max(0, i-ctxLines)
			if start < i {
				h.Before = make([]string, 0, i-start)
				for j := start; j < i; j++ {
					h.Before = append(h.Before, mcpkit.TruncateEllipsis(lines[j], maxSearchLineBytes))
				}
			}
			end := min(len(lines)-1, i+ctxLines)
			if end > i {
				h.After = make([]string, 0, end-i)
				for j := i + 1; j <= end; j++ {
					h.After = append(h.After, mcpkit.TruncateEllipsis(lines[j], maxSearchLineBytes))
				}
			}
		}
		hits = append(hits, h)
	}
	return hits
}
