package files

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/florune/anvil-mcp/internal/mcpkit"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxFindResultsCap = 1000
	maxFindVisited    = 200000
)

type fileFindInput struct {
	Pattern        string `json:"pattern" jsonschema:"Glob or plain text. Without '/' it matches file names (*Dialog*.cs, *.vue, config.yaml); with '/' it matches the relative path (src/**/*.ts). Plain text without wildcards matches names containing it. Case-insensitive"`
	Path           string `json:"path,omitempty" jsonschema:"Directory to search (default: the workspace root)"`
	Type           string `json:"type,omitempty" jsonschema:"file (default), dir or any"`
	Sort           string `json:"sort,omitempty" jsonschema:"path (default), mtime (newest first) or size (largest first)"`
	MaxResults     int    `json:"max_results,omitempty" jsonschema:"Maximum results (default 100, max 1000)"`
	Offset         int    `json:"offset,omitempty" jsonschema:"Skip this many results (for paging)"`
	IncludeIgnored bool   `json:"include_ignored,omitempty" jsonschema:"Also search node_modules, .git, vendor, dist, bin, obj and similar directories"`
}

type foundEntry struct {
	Path     string `json:"path"`
	Dir      bool   `json:"dir,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Modified string `json:"modified"`
}

type fileFindOutput struct {
	Root    string       `json:"root"`
	Pattern string       `json:"pattern"`
	Entries []foundEntry `json:"entries"`
	mcpkit.Page
	Hints []string `json:"hints,omitempty"`
}

func (m *Module) registerFileFind(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "file_find",
		Description: "Use instead of Get-ChildItem -Recurse/dir /s/find to locate files or directories by name. Skips node_modules, .git, " +
			"vendor, dist, bin, obj and other noise by default; supports ** globs, plain-text name search, sorting by mtime/size and paging. " +
			"Example: {pattern: \"*Dialog*.cs\"} or {pattern: \"src/**/*.vue\", sort: \"mtime\"}.",
		Annotations: mcpkit.ReadOnlyAnnotations("Find Files"),
	}, m.handleFileFind)
}

func (m *Module) handleFileFind(ctx context.Context, _ *mcp.CallToolRequest, in fileFindInput) (*mcp.CallToolResult, any, error) {
	pattern := strings.TrimSpace(in.Pattern)
	if pattern == "" {
		return mcpkit.ErrorWithHints("pattern is required", "e.g. *.go, *Dialog*, src/**/*.ts"), nil, nil
	}
	dir := in.Path
	if strings.TrimSpace(dir) == "" {
		dir = m.guard.Base()
	}
	root, err := m.guard.ResolveExisting(dir)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return mcpkit.ErrorWithHints(fmt.Sprintf("%s is not a directory", root), "path must be a directory to search in"), nil, nil
	}

	matcher, err := compileFindPattern(pattern)
	if err != nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("invalid pattern %q: %v", pattern, err)), nil, nil
	}
	wantType := strings.ToLower(strings.TrimSpace(in.Type))
	switch wantType {
	case "":
		wantType = "file"
	case "file", "dir", "any":
	default:
		return mcpkit.ErrorWithHints(fmt.Sprintf("invalid type %q", in.Type), "use file, dir or any"), nil, nil
	}
	limit := in.MaxResults
	if limit <= 0 {
		limit = m.cfg.MaxFindResults
		if limit <= 0 {
			limit = 100
		}
	}
	limit = min(limit, maxFindResultsCap)

	type hit struct {
		rel  string
		dir  bool
		size int64
		mod  time.Time
	}
	var hits []hit
	visited := 0
	var near nearNames
	stopped := false
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil || visited >= maxFindVisited {
			stopped = true
			return filepath.SkipAll
		}
		visited++
		if p == root {
			return nil
		}
		name := d.Name()
		if d.IsDir() && !in.IncludeIgnored && ignoredDirs[name] {
			return filepath.SkipDir
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		relSlash := filepath.ToSlash(rel)
		isDir := d.IsDir()
		typeOK := wantType == "any" || (wantType == "dir") == isDir
		if typeOK && matcher(name, relSlash) {
			h := hit{rel: rel, dir: isDir}
			if info, err := d.Info(); err == nil {
				h.mod = info.ModTime()
				if !isDir {
					h.size = info.Size()
				}
			}
			hits = append(hits, h)
		} else if typeOK {
			near.offer(name, relSlash, pattern)
		}
		return nil
	})

	switch strings.ToLower(in.Sort) {
	case "mtime", "modified", "time":
		sort.SliceStable(hits, func(i, j int) bool { return hits[i].mod.After(hits[j].mod) })
	case "size":
		sort.SliceStable(hits, func(i, j int) bool { return hits[i].size > hits[j].size })
	default:
		sort.SliceStable(hits, func(i, j int) bool { return strings.ToLower(hits[i].rel) < strings.ToLower(hits[j].rel) })
	}

	offset := max(in.Offset, 0)
	page := hits
	if offset < len(page) {
		page = page[offset:]
	} else {
		page = nil
	}
	if len(page) > limit {
		page = page[:limit]
	}
	out := fileFindOutput{Root: root, Pattern: pattern, Page: mcpkit.NewPage(len(hits), offset, len(page))}
	out.Entries = make([]foundEntry, 0, len(page))
	for _, h := range page {
		out.Entries = append(out.Entries, foundEntry{Path: h.rel, Dir: h.dir, Size: h.size, Modified: h.mod.Format("2006-01-02 15:04")})
	}
	if strings.TrimSpace(in.Path) == "" && m.guard.BaseSource() == "first_root" {
		out.Hints = append(out.Hints, fmt.Sprintf("no project directory is known, so this searched %s; pass path with your project directory", root))
	}
	if stopped {
		out.Hints = append(out.Hints, fmt.Sprintf("search stopped after visiting %d entries; narrow path to a subdirectory", visited))
	}
	if len(hits) == 0 {
		if s := near.best(3); len(s) > 0 {
			out.Hints = append(out.Hints, "no match; similar names: "+strings.Join(s, ", "))
		}
		if !strings.ContainsAny(pattern, "*?[") {
			out.Hints = append(out.Hints, "plain text matches names containing it; add wildcards for exact globs (e.g. *.ts)")
		}
		if !in.IncludeIgnored {
			out.Hints = append(out.Hints, "ignored directories (node_modules, .git, dist, bin, obj...) were skipped; set include_ignored: true to search them")
		}
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

// compileFindPattern returns a matcher over (base name, slash-separated relative path).
func compileFindPattern(pattern string) (func(name, rel string) bool, error) {
	p := strings.ToLower(filepath.ToSlash(pattern))
	p = strings.TrimPrefix(p, "./")
	if !strings.ContainsAny(p, "*?[") {
		if strings.Contains(p, "/") {
			return func(_, rel string) bool { return strings.Contains(strings.ToLower(rel), p) }, nil
		}
		return func(name, _ string) bool { return strings.Contains(strings.ToLower(name), p) }, nil
	}
	if !strings.Contains(p, "/") {
		if _, err := path.Match(p, ""); err != nil {
			return nil, err
		}
		return func(name, _ string) bool {
			ok, _ := path.Match(p, strings.ToLower(name))
			return ok
		}, nil
	}
	re, err := globToRegexp(p)
	if err != nil {
		return nil, err
	}
	return func(_, rel string) bool { return re.MatchString(strings.ToLower(rel)) }, nil
}

// globToRegexp converts a slash glob with ** support into an anchored regexp.
func globToRegexp(glob string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		switch c {
		case '*':
			if i+1 < len(glob) && glob[i+1] == '*' {
				// "**/" matches zero or more directories; a bare "**" matches anything.
				if i+2 < len(glob) && glob[i+2] == '/' {
					b.WriteString("(?:.*/)?")
					i += 2
				} else {
					b.WriteString(".*")
					i++
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		case '[':
			end := strings.IndexByte(glob[i:], ']')
			if end < 0 {
				return nil, fmt.Errorf("unclosed '['")
			}
			b.WriteString(glob[i : i+end+1])
			i += end
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// nearNames keeps the closest non-matching names for "did you mean" hints.
type nearNames struct {
	items []nearItem
}

type nearItem struct {
	rel   string
	score int
}

func (n *nearNames) offer(name, rel, pattern string) {
	core := strings.ToLower(strings.Trim(pattern, "*?/"))
	if i := strings.LastIndexByte(core, '/'); i >= 0 {
		core = core[i+1:]
	}
	core = strings.Trim(core, "*?")
	if core == "" {
		return
	}
	lname := strings.ToLower(name)
	d := levenshtein(core, strings.TrimSuffix(lname, path.Ext(lname)))
	if d2 := levenshtein(core, lname); d2 < d {
		d = d2
	}
	if d > max(2, len(core)/3) {
		return
	}
	n.items = append(n.items, nearItem{rel, d})
	if len(n.items) > 50 {
		sort.SliceStable(n.items, func(i, j int) bool { return n.items[i].score < n.items[j].score })
		n.items = n.items[:10]
	}
}

func (n *nearNames) best(k int) []string {
	sort.SliceStable(n.items, func(i, j int) bool { return n.items[i].score < n.items[j].score })
	var out []string
	for i := 0; i < len(n.items) && i < k; i++ {
		out = append(out, n.items[i].rel)
	}
	return out
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}
