package security

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"unicode"
)

// ErrPathNotFound is returned (wrapped) when an input path does not exist.
var ErrPathNotFound = errors.New("path does not exist")

// normalizeUserPath cleans up common AI/user path spellings before resolution.
func normalizeUserPath(raw string) string {
	p := strings.TrimSpace(raw)
	// Strip one layer of surrounding quotes, a frequent artifact of shell habits.
	if len(p) >= 2 && ((p[0] == '"' && p[len(p)-1] == '"') || (p[0] == '\'' && p[len(p)-1] == '\'')) {
		p = strings.TrimSpace(p[1 : len(p)-1])
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[1:])
		}
	}
	if runtime.GOOS == "windows" {
		p = msysToWindows(p)
	}
	return p
}

// msysToWindows converts "/d/workspace/x" or "/mnt/d/workspace/x" to "D:\workspace\x".
func msysToWindows(p string) string {
	s := strings.ReplaceAll(p, `\`, "/")
	if strings.HasPrefix(s, "/mnt/") {
		s = s[4:]
	}
	if len(s) >= 2 && s[0] == '/' && unicode.IsLetter(rune(s[1])) && s[1] < 0x80 && (len(s) == 2 || s[2] == '/') {
		rest := ""
		if len(s) > 2 {
			rest = s[2:]
		}
		return strings.ToUpper(s[1:2]) + `:\` + filepath.FromSlash(strings.TrimPrefix(rest, "/"))
	}
	return p
}

// notExistError builds an actionable error: which directory was searched and
// which existing entries look most similar to the missing name.
func (g *Guard) notExistError(input, cleaned string) error {
	missing := filepath.Base(cleaned)
	dir := filepath.Dir(cleaned)
	for {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		missing = filepath.Base(dir)
		dir = parent
	}

	msg := fmt.Sprintf("%v: %q (resolved to %s)", ErrPathNotFound, input, cleaned)
	if !filepath.IsAbs(normalizeUserPath(input)) {
		msg += fmt.Sprintf("; relative paths resolve against %s, pass an absolute path if you meant another project", g.Base())
	}
	if resolvedDir, err := filepath.EvalSymlinks(dir); err == nil && g.isAllowed(normalizeDriveLetter(filepath.Clean(resolvedDir))) {
		if sugg := similarEntries(dir, missing, 3); len(sugg) > 0 {
			msg += fmt.Sprintf("; did you mean: %s", strings.Join(sugg, ", "))
		}
	}
	return errNotFoundWrapper{msg}
}

type errNotFoundWrapper struct{ msg string }

func (e errNotFoundWrapper) Error() string { return e.msg }
func (e errNotFoundWrapper) Unwrap() error { return ErrPathNotFound }

func similarEntries(dir, name string, limit int) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	target := strings.ToLower(name)
	type cand struct {
		path  string
		score int
	}
	var cands []cand
	for _, e := range entries {
		n := strings.ToLower(e.Name())
		d := levenshtein(target, n)
		switch {
		case strings.Contains(n, target) || strings.Contains(target, n):
			d = d / 2
		case strings.TrimSuffix(n, filepath.Ext(n)) == strings.TrimSuffix(target, filepath.Ext(target)):
			d = 0
		}
		maxDist := max(2, len(target)/2)
		if d <= maxDist {
			cands = append(cands, cand{filepath.Join(dir, e.Name()), d})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score < cands[j].score })
	out := make([]string, 0, limit)
	for i := 0; i < len(cands) && i < limit; i++ {
		out = append(out, cands[i].path)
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
