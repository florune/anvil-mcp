package search

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/textenc"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxSearchHitsCap   = 500
	maxContextLinesCap = 10
	maxSearchLineBytes = 240
	maxQueries         = 10
	diagCacheBytes     = 64 << 20
)

type fastSearchInput struct {
	Path           string   `json:"path,omitempty" jsonschema:"File or directory to search (default: the workspace root)"`
	Query          string   `json:"query,omitempty" jsonschema:"Text to search for (literal unless regex is true)"`
	Queries        []string `json:"queries,omitempty" jsonschema:"Several queries at once; a line matches if any query matches (max 10)"`
	Regex          bool     `json:"regex,omitempty" jsonschema:"Treat queries as regular expressions (RE2 syntax; escape ( ) [ ] . * + ? | { } ^ $ \\ for literal characters)"`
	CaseSensitive  bool     `json:"case_sensitive,omitempty" jsonschema:"Match case (default false)"`
	Glob           string   `json:"glob,omitempty" jsonschema:"Only files matching these comma-separated globs (e.g. *.go or *.ts,*.vue or src/**/*.cs)"`
	Exclude        string   `json:"exclude,omitempty" jsonschema:"Skip files matching these comma-separated globs (e.g. *_test.go,*.min.js)"`
	Output         string   `json:"output,omitempty" jsonschema:"lines (default: matching lines with context), files (only file names) or count (match count per file)"`
	ContextLines   *int     `json:"context_lines,omitempty" jsonschema:"Lines of context before/after each match in lines mode (default 2, max 10)"`
	MaxHits        int      `json:"max_hits,omitempty" jsonschema:"Maximum matching lines (lines mode) or files (files/count mode) returned (default 100, max 500)"`
	IncludeIgnored bool     `json:"include_ignored,omitempty" jsonschema:"Also search node_modules, .git, vendor, dist, bin and similar directories"`
}

type lineHit struct {
	Line   int      `json:"line"`
	Text   string   `json:"text"`
	Query  string   `json:"query,omitempty"`
	Before []string `json:"before,omitempty"`
	After  []string `json:"after,omitempty"`
}

type fileResult struct {
	File  string    `json:"file"`
	Count int       `json:"count"`
	Hits  []lineHit `json:"hits,omitempty"`
}

type fastSearchOutput struct {
	Root          string       `json:"root"`
	Output        string       `json:"output"`
	Queries       []string     `json:"queries"`
	Regex         bool         `json:"regex"`
	CaseSensitive bool         `json:"case_sensitive"`
	FilesScanned  int          `json:"files_scanned"`
	MatchedFiles  int          `json:"matched_files"`
	TotalHits     int          `json:"total_hits"`
	Truncated     bool         `json:"truncated"`
	Files         []fileResult `json:"files"`
	Hints         []string     `json:"hints,omitempty"`
}

func (m *Module) registerFastSearch(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "fast_search",
		Description: "Use instead of Select-String/findstr/grep. Concurrent literal or regex search over a file or directory tree, " +
			"grouped by file. Searches GBK/UTF-16 files correctly, skips node_modules/.git/bin/obj and binaries, supports several queries at once, " +
			"glob/exclude filters and output modes (lines, files, count). When nothing matches it explains why (unescaped regex characters, case, globs). " +
			"Example: {query: \"TODO\", glob: \"*.go\", output: \"files\"}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Fast Concurrent Search",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleFastSearch)
}

type searchJob struct {
	absPath string
	relPath string
}

type searchParams struct {
	matchers []func(string) bool
	queries  []string
	ctxLines int
	withHits bool
}

type fileScan struct {
	scanned bool
	count   int
	hits    []lineHit
}

func (m *Module) handleFastSearch(ctx context.Context, _ *mcp.CallToolRequest, in fastSearchInput) (*mcp.CallToolResult, any, error) {
	queries := append([]string(nil), in.Queries...)
	if in.Query != "" {
		queries = append([]string{in.Query}, queries...)
	}
	queries = nonEmpty(queries)
	if len(queries) == 0 {
		return mcpkit.ErrorWithHints("query is required", "pass query, or queries for several alternatives"), nil, nil
	}
	if len(queries) > maxQueries {
		return mcpkit.ErrorWithHints(fmt.Sprintf("too many queries (%d, max %d)", len(queries), maxQueries)), nil, nil
	}
	mode := strings.ToLower(strings.TrimSpace(in.Output))
	switch mode {
	case "":
		mode = "lines"
	case "lines", "files", "count":
	default:
		return mcpkit.ErrorWithHints(fmt.Sprintf("invalid output %q", in.Output), "use lines, files or count"), nil, nil
	}

	path := in.Path
	if strings.TrimSpace(path) == "" {
		path = m.guard.Base()
	}
	resolved, err := m.guard.ResolveExisting(path)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("stat %s: %v", resolved, err)), nil, nil
	}
	globs, err := parseGlobPatterns(in.Glob)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}
	excludes, err := parseGlobPatterns(in.Exclude)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}

	ctxLines := m.cfg.DefaultContextLines
	if in.ContextLines != nil {
		ctxLines = *in.ContextLines
	}
	ctxLines = min(max(ctxLines, 0), maxContextLinesCap)
	maxHits := in.MaxHits
	if maxHits <= 0 {
		maxHits = m.cfg.MaxMatches
	}
	if maxHits <= 0 {
		maxHits = 100
	}
	maxHits = min(maxHits, maxSearchHitsCap)

	matchers, err := compileMatchers(queries, in.Regex, in.CaseSensitive)
	if err != nil {
		hints := []string{"set regex: false to search for the text literally"}
		if !in.Regex {
			hints = nil
		}
		return mcpkit.ErrorWithHints(fmt.Sprintf("invalid regular expression: %v", err), hints...), nil, nil
	}

	jobs, err := m.collectJobs(ctx, resolved, info, globs, excludes, in.IncludeIgnored)
	if err != nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("walk %s: %v", resolved, err)), nil, nil
	}

	cache := &textCache{limit: diagCacheBytes, texts: make([]string, len(jobs))}
	params := searchParams{matchers: matchers, queries: queries, ctxLines: ctxLines, withHits: mode == "lines"}
	scans := m.scanJobs(ctx, jobs, params, cache)
	if err := ctx.Err(); err != nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("search canceled: %v", err)), nil, nil
	}

	out := fastSearchOutput{Root: resolved, Output: mode, Queries: queries, Regex: in.Regex, CaseSensitive: in.CaseSensitive, Files: []fileResult{}}
	returnedHits := 0
	for i, sc := range scans {
		if sc.scanned {
			out.FilesScanned++
		}
		if sc.count == 0 {
			continue
		}
		out.MatchedFiles++
		out.TotalHits += sc.count
		fr := fileResult{File: jobs[i].relPath, Count: sc.count}
		switch mode {
		case "lines":
			if returnedHits >= maxHits {
				out.Truncated = true
				continue
			}
			take := min(len(sc.hits), maxHits-returnedHits)
			if take < len(sc.hits) {
				out.Truncated = true
			}
			fr.Hits = sc.hits[:take]
			returnedHits += take
		default:
			if len(out.Files) >= maxHits {
				out.Truncated = true
				continue
			}
		}
		out.Files = append(out.Files, fr)
	}
	if len(queries) == 1 {
		for fi := range out.Files {
			for hi := range out.Files[fi].Hits {
				out.Files[fi].Hits[hi].Query = ""
			}
		}
	}
	if out.Truncated {
		out.Hints = append(out.Hints, "results truncated: narrow path/glob, use output: \"files\" to list matching files, or raise max_hits")
	}
	if out.TotalHits == 0 {
		out.Hints = append(out.Hints, m.diagnoseNoMatch(ctx, in, queries, resolved, info, jobs, cache, globs, excludes)...)
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

func nonEmpty(xs []string) []string {
	var out []string
	for _, x := range xs {
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

func (m *Module) collectJobs(ctx context.Context, root string, info os.FileInfo, globs, excludes []string, includeIgnored bool) ([]searchJob, error) {
	var jobs []searchJob
	if !info.IsDir() {
		base := filepath.Base(root)
		if matchGlobs(base, base, globs) && !matchExclude(base, base, excludes) {
			jobs = append(jobs, searchJob{absPath: root, relPath: base})
		}
		return jobs, nil
	}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if p == root {
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		if relErr != nil {
			rel = d.Name()
		}
		relSlash := filepath.ToSlash(rel)
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			safe, symErr := m.guard.ResolveExisting(p)
			if symErr != nil {
				return nil
			}
			if st, stErr := os.Stat(safe); stErr != nil || st.IsDir() {
				return nil
			}
			if matchGlobs(d.Name(), relSlash, globs) && !matchExclude(d.Name(), relSlash, excludes) {
				jobs = append(jobs, searchJob{absPath: safe, relPath: relSlash})
			}
			return nil
		}
		if d.IsDir() {
			if !includeIgnored && isIgnoredDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if matchGlobs(d.Name(), relSlash, globs) && !matchExclude(d.Name(), relSlash, excludes) {
			jobs = append(jobs, searchJob{absPath: p, relPath: relSlash})
		}
		return nil
	})
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].relPath < jobs[j].relPath })
	return jobs, err
}

func matchExclude(name, rel string, excludes []string) bool {
	return len(excludes) > 0 && matchGlobs(name, rel, excludes)
}

// textCache keeps decoded file texts (up to limit bytes) so a zero-hit search
// can be re-run with alternative settings without re-reading the disk.
type textCache struct {
	mu    sync.Mutex
	limit int64
	used  int64
	texts []string
	full  atomic.Bool
}

func (c *textCache) put(i int, s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.used+int64(len(s)) > c.limit {
		c.full.Store(true)
		return
	}
	c.used += int64(len(s))
	c.texts[i] = s
}

func (m *Module) scanJobs(ctx context.Context, jobs []searchJob, p searchParams, cache *textCache) []fileScan {
	scans := make([]fileScan, len(jobs))
	workers := min(max(runtime.NumCPU(), 1), 8, max(len(jobs), 1))
	idx := make(chan int, len(jobs))
	for i := range jobs {
		idx <- i
	}
	close(idx)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range idx {
				if ctx.Err() != nil {
					return
				}
				data, _, err := m.readFileLimited(jobs[i].absPath)
				if err != nil {
					continue
				}
				text, _, err := textenc.Decode(data)
				if err != nil {
					continue // binary
				}
				if cache != nil {
					cache.put(i, text)
				}
				scans[i] = scanText(text, p)
			}
		}()
	}
	wg.Wait()
	return scans
}

func scanText(text string, p searchParams) fileScan {
	sc := fileScan{scanned: true}
	text = strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if text == "" {
		return sc
	}
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		qi := -1
		for k, match := range p.matchers {
			if match(line) {
				qi = k
				break
			}
		}
		if qi < 0 {
			continue
		}
		sc.count++
		if !p.withHits || len(sc.hits) >= maxSearchHitsCap {
			continue
		}
		h := lineHit{Line: i + 1, Text: mcpkit.TruncateEllipsis(line, maxSearchLineBytes), Query: p.queries[qi]}
		if p.ctxLines > 0 {
			for j := max(0, i-p.ctxLines); j < i; j++ {
				h.Before = append(h.Before, mcpkit.TruncateEllipsis(lines[j], maxSearchLineBytes))
			}
			for j := i + 1; j <= min(len(lines)-1, i+p.ctxLines); j++ {
				h.After = append(h.After, mcpkit.TruncateEllipsis(lines[j], maxSearchLineBytes))
			}
		}
		sc.hits = append(sc.hits, h)
	}
	return sc
}

func compileMatchers(queries []string, isRegex, caseSensitive bool) ([]func(string) bool, error) {
	out := make([]func(string) bool, 0, len(queries))
	for _, q := range queries {
		f, err := compileLineMatcher(q, isRegex, caseSensitive)
		if err != nil {
			return nil, fmt.Errorf("%q: %v", q, err)
		}
		out = append(out, f)
	}
	return out, nil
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
		return func(line string) bool { return strings.Contains(line, query) }, nil
	}
	needle := strings.ToLower(query)
	return func(line string) bool { return strings.Contains(strings.ToLower(line), needle) }, nil
}

// countIn counts matching lines over cached texts with alternative settings.
func countIn(cache *textCache, queries []string, isRegex, caseSensitive bool) (int, bool) {
	if cache == nil || cache.full.Load() {
		return 0, false
	}
	matchers, err := compileMatchers(queries, isRegex, caseSensitive)
	if err != nil {
		return 0, true
	}
	n := 0
	for _, t := range cache.texts {
		if t != "" {
			n += scanText(t, searchParams{matchers: matchers, queries: queries}).count
		}
	}
	return n, true
}

var regexLooking = regexp.MustCompile(`\.\*|\.\+|\\[dwsbDWS]|\\[(){}\[\].|]|\[[^\]]+\]|\|`)

// diagnoseNoMatch explains a zero-hit search and suggests the corrected call.
func (m *Module) diagnoseNoMatch(ctx context.Context, in fastSearchInput, queries []string, root string, info os.FileInfo,
	jobs []searchJob, cache *textCache, globs, excludes []string) []string {
	var hints []string
	if len(jobs) == 0 {
		hints = append(hints, "no files were searched: check path, glob and exclude")
	}
	if in.Regex {
		var metaQ []string
		for _, q := range queries {
			if regexp.QuoteMeta(q) != q {
				metaQ = append(metaQ, q)
			}
		}
		if len(metaQ) > 0 {
			if n, ok := countIn(cache, queries, false, in.CaseSensitive); ok && n > 0 {
				hints = append(hints, fmt.Sprintf("with regex: true nothing matched, but the same text searched literally (regex: false) matches %d line(s): characters like ( ) [ ] . * + ? | are regex syntax and must be escaped with \\ to match literally", n))
			}
		}
	} else {
		for _, q := range queries {
			if regexLooking.MatchString(q) {
				if n, ok := countIn(cache, queries, true, in.CaseSensitive); ok && n > 0 {
					hints = append(hints, fmt.Sprintf("the query looks like a regular expression; with regex: true it matches %d line(s)", n))
				}
				break
			}
		}
	}
	if in.CaseSensitive {
		if n, ok := countIn(cache, queries, in.Regex, false); ok && n > 0 {
			hints = append(hints, fmt.Sprintf("case_sensitive is true; ignoring case finds %d line(s)", n))
		}
	}
	if info.IsDir() && (len(globs) > 0 || len(excludes) > 0) && ctx.Err() == nil {
		all, err := m.collectJobs(ctx, root, info, nil, nil, in.IncludeIgnored)
		if err == nil && len(all) > len(jobs) && len(all) <= 20000 {
			matchers, err := compileMatchers(queries, in.Regex, in.CaseSensitive)
			if err == nil {
				scans := m.scanJobs(ctx, all, searchParams{matchers: matchers, queries: queries}, nil)
				var where []string
				total := 0
				for i, sc := range scans {
					if sc.count > 0 {
						total += sc.count
						if len(where) < 3 {
							where = append(where, all[i].relPath)
						}
					}
				}
				if total > 0 {
					hints = append(hints, fmt.Sprintf("glob/exclude filtered out every match; without them there are %d match(es), e.g. in %s", total, strings.Join(where, ", ")))
				}
			}
		}
	}
	if info.IsDir() && !in.IncludeIgnored {
		hints = append(hints, "node_modules, .git, vendor, dist, build, bin, obj and similar directories were skipped; set include_ignored: true to search them")
	}
	if strings.TrimSpace(in.Path) == "" && m.guard.BaseSource() == "first_root" {
		hints = append(hints, fmt.Sprintf("no project directory is known, so this searched %s; pass path with your project directory", root))
	}
	return hints
}
