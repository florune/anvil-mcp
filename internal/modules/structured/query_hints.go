package structured

import (
	"fmt"
	"sort"
	"strings"
)

// queryMiss explains why a path did not resolve: the longest prefix that
// exists, what is available there, and the closest key name.
type queryMiss struct {
	FoundPrefix string   `json:"found_prefix"`
	MissingAt   string   `json:"missing_at"`
	Available   []string `json:"available,omitempty"`
	DidYouMean  string   `json:"did_you_mean,omitempty"`
	Note        string   `json:"note,omitempty"`
}

const maxAvailableKeys = 40

func diagnoseMiss(doc any, tokens []pathToken) *queryMiss {
	cur := doc
	for i, tok := range tokens {
		prefix := tokensToExpr(tokens[:i])
		miss := &queryMiss{FoundPrefix: prefix, MissingAt: tokensToExpr(tokens[:i+1])}
		switch tok.kind {
		case tokKey:
			m, ok := cur.(map[string]any)
			if !ok {
				miss.Note = fmt.Sprintf("%s is %s, not an object", displayPrefix(prefix), describe(cur))
				return miss
			}
			child, exists := m[tok.key]
			if !exists {
				keys := make([]string, 0, len(m))
				for k := range m {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				miss.DidYouMean = closestKey(tok.key, keys)
				if len(keys) > maxAvailableKeys {
					keys = append(keys[:maxAvailableKeys], fmt.Sprintf("... (%d more)", len(m)-maxAvailableKeys))
				}
				miss.Available = keys
				return miss
			}
			cur = child
		case tokIndex:
			arr, ok := cur.([]any)
			if !ok {
				miss.Note = fmt.Sprintf("%s is %s, not an array", displayPrefix(prefix), describe(cur))
				return miss
			}
			if tok.index >= len(arr) {
				miss.Note = fmt.Sprintf("%s has %d element(s); valid indexes are 0..%d", displayPrefix(prefix), len(arr), len(arr)-1)
				return miss
			}
			cur = arr[tok.index]
		case tokWildcard:
			// Wildcards that match nothing: report what is there.
			miss.Note = fmt.Sprintf("the wildcard at %s matched nothing", displayPrefix(prefix))
			return miss
		}
	}
	return nil
}

func displayPrefix(p string) string {
	if p == "" {
		return "the document root"
	}
	return p
}

func describe(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case map[string]any:
		return "an object"
	case []any:
		return fmt.Sprintf("an array of %d", len(x))
	case string:
		return fmt.Sprintf("a string (%q)", truncate(x, 40))
	default:
		return fmt.Sprintf("a %T (%v)", v, v)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func tokensToExpr(toks []pathToken) string {
	var b strings.Builder
	for _, t := range toks {
		switch t.kind {
		case tokKey:
			if strings.ContainsAny(t.key, ".[]\"' ") || t.key == "" {
				fmt.Fprintf(&b, "[%q]", t.key)
			} else {
				if b.Len() > 0 {
					b.WriteByte('.')
				}
				b.WriteString(t.key)
			}
		case tokIndex:
			fmt.Fprintf(&b, "[%d]", t.index)
		case tokWildcard:
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteByte('*')
		}
	}
	return b.String()
}

// closestKey returns the most similar key (case-insensitive edit distance,
// with prefix/containment bonuses), or "" if nothing is reasonably close.
func closestKey(want string, keys []string) string {
	lw := strings.ToLower(want)
	best, bestScore := "", 1<<30
	for _, k := range keys {
		lk := strings.ToLower(k)
		if lk == lw {
			return k
		}
		d := editDistance(lw, lk)
		if strings.HasPrefix(lk, lw) || strings.HasPrefix(lw, lk) {
			d = d/2 + 0
		}
		if d < bestScore {
			best, bestScore = k, d
		}
	}
	if bestScore <= max(2, len(want)/3) {
		return best
	}
	return ""
}

func editDistance(a, b string) int {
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
