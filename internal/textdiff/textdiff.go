package textdiff

import (
	"fmt"
	"strings"
)

// Unified returns a compact unified diff between before and after (LF-normalized input expected).
func Unified(name, before, after string) string {
	a := splitLinesNoTrailingEmpty(before)
	b := splitLinesNoTrailingEmpty(after)

	type diffOp struct {
		kind byte // ' ', '-', '+'
		text string
	}

	var ops []diffOp
	// Trim common prefix and suffix to keep LCS table tiny even on large files.
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}

	for i := 0; i < prefix; i++ {
		ops = append(ops, diffOp{' ', a[i]})
	}

	midA := a[prefix : len(a)-suffix]
	midB := b[prefix : len(b)-suffix]

	if len(midA)*len(midB) <= 250000 {
		// Exact LCS diff on changed middle region.
		m, n := len(midA), len(midB)
		dp := make([][]int, m+1)
		for i := range dp {
			dp[i] = make([]int, n+1)
		}
		for i := m - 1; i >= 0; i-- {
			for j := n - 1; j >= 0; j-- {
				if midA[i] == midB[j] {
					dp[i][j] = dp[i+1][j+1] + 1
				} else if dp[i+1][j] >= dp[i][j+1] {
					dp[i][j] = dp[i+1][j]
				} else {
					dp[i][j] = dp[i][j+1]
				}
			}
		}
		i, j := 0, 0
		for i < m && j < n {
			if midA[i] == midB[j] {
				ops = append(ops, diffOp{' ', midA[i]})
				i++
				j++
			} else if dp[i+1][j] >= dp[i][j+1] {
				ops = append(ops, diffOp{'-', midA[i]})
				i++
			} else {
				ops = append(ops, diffOp{'+', midB[j]})
				j++
			}
		}
		for ; i < m; i++ {
			ops = append(ops, diffOp{'-', midA[i]})
		}
		for ; j < n; j++ {
			ops = append(ops, diffOp{'+', midB[j]})
		}
	} else {
		// Fallback for huge changed blocks to keep memory linear.
		for _, line := range midA {
			ops = append(ops, diffOp{'-', line})
		}
		for _, line := range midB {
			ops = append(ops, diffOp{'+', line})
		}
	}

	for i := len(a) - suffix; i < len(a); i++ {
		ops = append(ops, diffOp{' ', a[i]})
	}

	// Build unified hunks with 3 lines of context.
	const ctxLines = 3
	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", name, name)

	// Find changed op indices.
	var changedIdx []int
	for idx, op := range ops {
		if op.kind != ' ' {
			changedIdx = append(changedIdx, idx)
		}
	}
	if len(changedIdx) == 0 {
		return ""
	}

	type span struct{ start, end int }
	var hunks []span
	for _, idx := range changedIdx {
		s := max(0, idx-ctxLines)
		e := min(len(ops), idx+ctxLines+1)
		if len(hunks) > 0 && s <= hunks[len(hunks)-1].end {
			hunks[len(hunks)-1].end = e
		} else {
			hunks = append(hunks, span{s, e})
		}
	}

	for _, h := range hunks {
		oldLine, newLine := 1, 1
		for i := 0; i < h.start; i++ {
			if ops[i].kind != '+' {
				oldLine++
			}
			if ops[i].kind != '-' {
				newLine++
			}
		}
		oldCount, newCount := 0, 0
		for i := h.start; i < h.end; i++ {
			if ops[i].kind != '+' {
				oldCount++
			}
			if ops[i].kind != '-' {
				newCount++
			}
		}
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", oldLine, oldCount, newLine, newCount)
		for i := h.start; i < h.end; i++ {
			out.WriteByte(ops[i].kind)
			out.WriteString(ops[i].text)
			out.WriteByte('\n')
		}
	}

	return strings.TrimRight(out.String(), "\n")
}

func splitLinesNoTrailingEmpty(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}
