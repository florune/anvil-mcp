package structured

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

type tokenKind int

const (
	tokKey tokenKind = iota
	tokIndex
	tokWildcard
)

type pathToken struct {
	kind  tokenKind
	key   string
	index int
}

// parsePathExpr parses expressions like:
//   - "" (root)
//   - "server.port"
//   - "items[0].name"
//   - "mcpServers.*"
//   - "items[*].name"
//   - `["a.b"].c` or `['a.b'].c`
//   - optional JSONPath-style leading "$" or "."
func parsePathExpr(expr string) ([]pathToken, error) {
	s := strings.TrimSpace(expr)
	if s == "" || s == "$" || s == "." {
		return nil, nil
	}
	if strings.HasPrefix(s, "$") {
		s = s[1:]
		if strings.HasPrefix(s, ".") {
			s = s[1:]
		}
	} else if strings.HasPrefix(s, ".") {
		s = s[1:]
	}
	if s == "" {
		return nil, nil
	}

	var tokens []pathToken
	i := 0
	n := len(s)

	for i < n {
		switch s[i] {
		case '.':
			i++
			if i >= n {
				return nil, fmt.Errorf("trailing dot in query %q", expr)
			}
			if s[i] == '.' {
				return nil, fmt.Errorf("unexpected '..' in query %q", expr)
			}
		case '[':
			i++
			if i >= n {
				return nil, fmt.Errorf("unclosed '[' in query %q", expr)
			}
			// Skip whitespace inside brackets.
			for i < n && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
			if i >= n {
				return nil, fmt.Errorf("unclosed '[' in query %q", expr)
			}

			if s[i] == '"' || s[i] == '\'' {
				quote := s[i]
				i++
				var b strings.Builder
				closed := false
				for i < n {
					c := s[i]
					if c == '\\' && i+1 < n {
						i++
						b.WriteByte(s[i])
						i++
						continue
					}
					if c == quote {
						closed = true
						i++
						break
					}
					b.WriteByte(c)
					i++
				}
				if !closed {
					return nil, fmt.Errorf("unclosed quoted key in query %q", expr)
				}
				for i < n && (s[i] == ' ' || s[i] == '\t') {
					i++
				}
				if i >= n || s[i] != ']' {
					return nil, fmt.Errorf("expected ']' after quoted key in query %q", expr)
				}
				i++
				tokens = append(tokens, pathToken{kind: tokKey, key: b.String()})
			} else {
				end := strings.IndexByte(s[i:], ']')
				if end < 0 {
					return nil, fmt.Errorf("unclosed '[' in query %q", expr)
				}
				inner := strings.TrimSpace(s[i : i+end])
				i = i + end + 1
				if inner == "*" {
					tokens = append(tokens, pathToken{kind: tokWildcard})
				} else {
					idx, err := strconv.Atoi(inner)
					if err != nil || idx < 0 {
						return nil, fmt.Errorf("invalid array index %q in query %q", inner, expr)
					}
					tokens = append(tokens, pathToken{kind: tokIndex, index: idx})
				}
			}
		default:
			start := i
			for i < n && s[i] != '.' && s[i] != '[' {
				if s[i] == ']' {
					return nil, fmt.Errorf("unexpected ']' in query %q", expr)
				}
				i++
			}
			seg := s[start:i]
			if seg == "" {
				return nil, fmt.Errorf("empty path segment in query %q", expr)
			}
			if seg == "*" {
				tokens = append(tokens, pathToken{kind: tokWildcard})
			} else {
				tokens = append(tokens, pathToken{kind: tokKey, key: seg})
			}
		}
	}

	return tokens, nil
}

func evalQuery(node any, tokens []pathToken) (any, bool) {
	if len(tokens) == 0 {
		return node, true
	}
	if node == nil {
		return nil, false
	}

	tok := tokens[0]
	rest := tokens[1:]

	switch tok.kind {
	case tokKey:
		m, ok := node.(map[string]any)
		if !ok {
			return nil, false
		}
		child, exists := m[tok.key]
		if !exists {
			return nil, false
		}
		return evalQuery(child, rest)

	case tokIndex:
		arr, ok := node.([]any)
		if !ok || tok.index < 0 || tok.index >= len(arr) {
			return nil, false
		}
		return evalQuery(arr[tok.index], rest)

	case tokWildcard:
		switch v := node.(type) {
		case map[string]any:
			if len(rest) == 0 {
				return v, true
			}
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			out := make(map[string]any)
			for _, k := range keys {
				if sub, ok := evalQuery(v[k], rest); ok {
					out[k] = sub
				}
			}
			if len(out) == 0 {
				return nil, false
			}
			return out, true

		case []any:
			if len(rest) == 0 {
				return v, true
			}
			out := make([]any, 0, len(v))
			for _, item := range v {
				if sub, ok := evalQuery(item, rest); ok {
					out = append(out, sub)
				}
			}
			if len(out) == 0 {
				return nil, false
			}
			return out, true
		default:
			return nil, false
		}
	}
	return nil, false
}

func setQuery(root any, tokens []pathToken, val any) (any, error) {
	if len(tokens) == 0 {
		return nil, errors.New("query must not be empty for struct_patch")
	}
	for _, tok := range tokens {
		if tok.kind == tokWildcard {
			return nil, errors.New("wildcard '*' is not supported in struct_patch")
		}
	}
	return setRecursive(root, tokens, val)
}

func setRecursive(node any, tokens []pathToken, val any) (any, error) {
	tok := tokens[0]
	isLast := len(tokens) == 1

	switch tok.kind {
	case tokKey:
		var m map[string]any
		if node == nil {
			m = make(map[string]any)
		} else {
			var ok bool
			m, ok = node.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("cannot access key %q on non-object (%T)", tok.key, node)
			}
		}
		if isLast {
			m[tok.key] = val
			return m, nil
		}
		child := m[tok.key]
		if child == nil {
			if tokens[1].kind == tokIndex {
				return nil, fmt.Errorf("cannot index into missing array at key %q", tok.key)
			}
			child = make(map[string]any)
		}
		updated, err := setRecursive(child, tokens[1:], val)
		if err != nil {
			return nil, err
		}
		m[tok.key] = updated
		return m, nil

	case tokIndex:
		arr, ok := node.([]any)
		if !ok {
			return nil, fmt.Errorf("cannot index [%d] on non-array (%T)", tok.index, node)
		}
		if tok.index < 0 || tok.index >= len(arr) {
			return nil, fmt.Errorf("array index %d out of range (length %d)", tok.index, len(arr))
		}
		if isLast {
			arr[tok.index] = val
			return arr, nil
		}
		updated, err := setRecursive(arr[tok.index], tokens[1:], val)
		if err != nil {
			return nil, err
		}
		arr[tok.index] = updated
		return arr, nil
	}

	return nil, errors.New("unsupported path token")
}

func deleteQuery(root any, tokens []pathToken) (any, bool, error) {
	if len(tokens) == 0 {
		return nil, false, errors.New("query must not be empty for delete")
	}
	for _, tok := range tokens {
		if tok.kind == tokWildcard {
			return nil, false, errors.New("wildcard '*' is not supported in struct_patch")
		}
	}
	return deleteRecursive(root, tokens)
}

func deleteRecursive(node any, tokens []pathToken) (any, bool, error) {
	if node == nil {
		return nil, false, nil
	}
	tok := tokens[0]
	isLast := len(tokens) == 1

	switch tok.kind {
	case tokKey:
		m, ok := node.(map[string]any)
		if !ok {
			return node, false, fmt.Errorf("cannot delete key %q on non-object (%T)", tok.key, node)
		}
		if isLast {
			if _, exists := m[tok.key]; !exists {
				return m, false, nil
			}
			delete(m, tok.key)
			return m, true, nil
		}
		child, exists := m[tok.key]
		if !exists {
			return m, false, nil
		}
		updated, deleted, err := deleteRecursive(child, tokens[1:])
		if err != nil {
			return node, false, err
		}
		if deleted {
			m[tok.key] = updated
		}
		return m, deleted, nil

	case tokIndex:
		arr, ok := node.([]any)
		if !ok {
			return node, false, fmt.Errorf("cannot index [%d] on non-array (%T)", tok.index, node)
		}
		if tok.index < 0 || tok.index >= len(arr) {
			return arr, false, fmt.Errorf("array index %d out of range (length %d)", tok.index, len(arr))
		}
		if isLast {
			updated := make([]any, 0, len(arr)-1)
			updated = append(updated, arr[:tok.index]...)
			updated = append(updated, arr[tok.index+1:]...)
			return updated, true, nil
		}
		updated, deleted, err := deleteRecursive(arr[tok.index], tokens[1:])
		if err != nil {
			return node, false, err
		}
		if deleted {
			arr[tok.index] = updated
		}
		return arr, deleted, nil
	}

	return node, false, errors.New("unsupported path token")
}
