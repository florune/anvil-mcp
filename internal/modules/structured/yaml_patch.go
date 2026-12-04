package structured

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// patchYAML applies a set or delete operation to raw YAML bytes while preserving key order,
// comments, quote styles, and (for single-line scalar updates) exact formatting and blank lines.
func patchYAML(origBytes []byte, tokens []pathToken, newVal any, isDelete bool) ([]byte, error) {
	hasBOM := bytes.HasPrefix(origBytes, []byte{0xEF, 0xBB, 0xBF})
	raw := bytes.TrimPrefix(origBytes, []byte{0xEF, 0xBB, 0xBF})

	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}

	// Empty YAML document: initialize a mapping root for set; nothing to delete for delete.
	if doc.Kind == 0 || len(doc.Content) == 0 {
		if isDelete {
			return origBytes, nil
		}
		doc = yaml.Node{
			Kind: yaml.DocumentNode,
			Content: []*yaml.Node{
				{Kind: yaml.MappingNode, Tag: "!!map"},
			},
		}
	}

	root := doc.Content[0]

	// Fast path: surgical single-line scalar replacement (preserves blank lines, quotes, comments, 1-line diff).
	if !isDelete && isSimpleScalarValue(newVal) {
		if targetNode, ok := findYAMLNode(root, tokens); ok && targetNode.Kind == yaml.ScalarNode {
			if patched, ok := trySurgicalScalarReplace(raw, targetNode, newVal); ok {
				// Verify the surgically patched YAML parses cleanly and yields the exact expected value.
				if reparsed, err := parseStructured(patched, "yaml"); err == nil {
					if got, found := evalQuery(reparsed, tokens); found && valuesEqual(got, newVal) {
						if hasBOM {
							return append([]byte{0xEF, 0xBB, 0xBF}, patched...), nil
						}
						return patched, nil
					}
				}
			}
		}
	}

	// General path: mutate yaml.Node CST directly (preserves key order, quotes, and comments).
	if isDelete {
		deleted, err := deleteYAMLNode(root, tokens)
		if err != nil {
			return nil, err
		}
		if !deleted {
			return origBytes, nil
		}
	} else {
		if err := setYAMLNode(&doc.Content[0], tokens, newVal); err != nil {
			return nil, err
		}
	}

	indent := detectYAMLIndent(raw)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(indent)
	if err := enc.Encode(&doc); err != nil {
		_ = enc.Close()
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}

	out := buf.Bytes()
	if hasBOM {
		out = append([]byte{0xEF, 0xBB, 0xBF}, out...)
	}
	return out, nil
}

func isSimpleScalarValue(v any) bool {
	switch x := v.(type) {
	case nil, bool, int, int64, uint64, float64:
		return true
	case string:
		return !strings.ContainsAny(x, "\r\n")
	default:
		return false
	}
}

func valuesEqual(a, b any) bool {
	if ai, aok := asInt64(a); aok {
		if bi, bok := asInt64(b); bok {
			return ai == bi
		}
	}
	return fmt.Sprintf("%T:%v", a, a) == fmt.Sprintf("%T:%v", b, b)
}

func asInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int64:
		return x, true
	case int32:
		return int64(x), true
	case uint64:
		if x <= 1<<63-1 {
			return int64(x), true
		}
		return 0, false
	default:
		return 0, false
	}
}

// trySurgicalScalarReplace replaces an existing single-line scalar token directly on its source line.
func trySurgicalScalarReplace(raw []byte, node *yaml.Node, newVal any) ([]byte, bool) {
	if node == nil || node.Line <= 0 || node.Column <= 0 {
		return nil, false
	}
	// Do not attempt single-line surgical edit on block scalars (| or >).
	if node.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return nil, false
	}

	hadCRLF := bytes.Contains(raw, []byte("\r\n"))
	norm := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	lineIdx := node.Line - 1
	if lineIdx < 0 || lineIdx >= len(lines) {
		return nil, false
	}

	line := lines[lineIdx]
	// yaml.Node.Column is 1-based rune/byte column in UTF-8. Convert rune column to byte offset safely.
	startByte, ok := runeColToByteOffset(line, node.Column-1)
	if !ok || startByte > len(line) {
		return nil, false
	}

	rest := line[startByte:]
	endRel, ok := findScalarEndOffset(rest, node.Style)
	if !ok {
		return nil, false
	}

	replacement, ok := formatYAMLScalarForStyle(newVal, node.Style)
	if !ok {
		return nil, false
	}

	lines[lineIdx] = line[:startByte] + replacement + rest[endRel:]
	result := strings.Join(lines, "\n")
	if hadCRLF {
		result = strings.ReplaceAll(result, "\n", "\r\n")
	}
	return []byte(result), true
}

func runeColToByteOffset(s string, col int) (int, bool) {
	if col < 0 {
		return 0, false
	}
	if col == 0 {
		return 0, true
	}
	rIdx := 0
	for byteIdx := range s {
		if rIdx == col {
			return byteIdx, true
		}
		rIdx++
	}
	if rIdx == col {
		return len(s), true
	}
	return 0, false
}

// findScalarEndOffset returns the byte length of the scalar token at the start of rest,
// stopping before any trailing whitespace or inline # comment.
func findScalarEndOffset(rest string, style yaml.Style) (int, bool) {
	if len(rest) == 0 {
		return 0, true
	}
	switch {
	case style&yaml.DoubleQuotedStyle != 0 || rest[0] == '"':
		if rest[0] != '"' {
			return 0, false
		}
		escaped := false
		for i := 1; i < len(rest); i++ {
			if escaped {
				escaped = false
				continue
			}
			if rest[i] == '\\' {
				escaped = true
				continue
			}
			if rest[i] == '"' {
				return i + 1, true
			}
		}
		return 0, false

	case style&yaml.SingleQuotedStyle != 0 || rest[0] == '\'':
		if rest[0] != '\'' {
			return 0, false
		}
		for i := 1; i < len(rest); i++ {
			if rest[i] == '\'' {
				if i+1 < len(rest) && rest[i+1] == '\'' {
					i++
					continue
				}
				return i + 1, true
			}
		}
		return 0, false

	default:
		// Plain scalar: ends before inline comment (whitespace + '#') or trailing whitespace or flow delimiters.
		end := len(rest)
		for i := 0; i < len(rest); i++ {
			if rest[i] == '#' && (i == 0 || rest[i-1] == ' ' || rest[i-1] == '\t') {
				end = i
				break
			}
			if rest[i] == ',' || rest[i] == ']' || rest[i] == '}' {
				end = i
				break
			}
		}
		trimmed := strings.TrimRight(rest[:end], " \t")
		return len(trimmed), true
	}
}

func formatYAMLScalarForStyle(val any, origStyle yaml.Style) (string, bool) {
	switch x := val.(type) {
	case nil:
		return "null", true
	case bool:
		return strconv.FormatBool(x), true
	case int:
		return strconv.Itoa(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case uint64:
		return strconv.FormatUint(x, 10), true
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64), true
	case string:
		if origStyle&yaml.DoubleQuotedStyle != 0 {
			return strconv.Quote(x), true
		}
		if origStyle&yaml.SingleQuotedStyle != 0 {
			return "'" + strings.ReplaceAll(x, "'", "''") + "'", true
		}
		// Let yaml.v3 encode safely if string has special YAML characters.
		var n yaml.Node
		if err := n.Encode(x); err != nil {
			return "", false
		}
		b, err := yaml.Marshal(&n)
		if err != nil {
			return "", false
		}
		out := strings.TrimSpace(string(b))
		if strings.ContainsAny(out, "\r\n") {
			return strconv.Quote(x), true
		}
		return out, true
	default:
		return "", false
	}
}

func findYAMLNode(node *yaml.Node, tokens []pathToken) (*yaml.Node, bool) {
	curr := unwrapAlias(node)
	for _, tok := range tokens {
		if curr == nil {
			return nil, false
		}
		switch tok.kind {
		case tokKey:
			if curr.Kind != yaml.MappingNode {
				return nil, false
			}
			var next *yaml.Node
			for i := 0; i+1 < len(curr.Content); i += 2 {
				if curr.Content[i].Value == tok.key {
					next = curr.Content[i+1]
					break
				}
			}
			if next == nil {
				return nil, false
			}
			curr = unwrapAlias(next)
		case tokIndex:
			if curr.Kind != yaml.SequenceNode || tok.index < 0 || tok.index >= len(curr.Content) {
				return nil, false
			}
			curr = unwrapAlias(curr.Content[tok.index])
		default:
			return nil, false
		}
	}
	return curr, curr != nil
}

func setYAMLNode(slot **yaml.Node, tokens []pathToken, val any) error {
	if len(tokens) == 0 {
		newNode, err := encodeYAMLValueNode(val, *slot)
		if err != nil {
			return err
		}
		*slot = newNode
		return nil
	}

	tok := tokens[0]
	rest := tokens[1:]
	curr := unwrapAlias(*slot)

	switch tok.kind {
	case tokWildcard:
		return fmt.Errorf("wildcard '*' is not supported in struct_patch")

	case tokKey:
		if curr == nil || curr.Kind == 0 || (curr.Kind == yaml.ScalarNode && curr.Tag == "!!null") {
			curr = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			*slot = curr
		}
		if curr.Kind != yaml.MappingNode {
			return fmt.Errorf("cannot set field %q on non-mapping YAML node", tok.key)
		}
		for i := 0; i+1 < len(curr.Content); i += 2 {
			if curr.Content[i].Value == tok.key {
				return setYAMLNode(&curr.Content[i+1], rest, val)
			}
		}
		keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: tok.key}
		var valNode *yaml.Node
		if err := setYAMLNode(&valNode, rest, val); err != nil {
			return err
		}
		curr.Content = append(curr.Content, keyNode, valNode)
		return nil

	case tokIndex:
		if curr == nil || curr.Kind != yaml.SequenceNode {
			return fmt.Errorf("cannot index [%d] on non-sequence YAML node", tok.index)
		}
		if tok.index < 0 || tok.index >= len(curr.Content) {
			return fmt.Errorf("array index [%d] out of range (length %d)", tok.index, len(curr.Content))
		}
		return setYAMLNode(&curr.Content[tok.index], rest, val)

	default:
		return fmt.Errorf("unsupported path token")
	}
}

func deleteYAMLNode(node *yaml.Node, tokens []pathToken) (bool, error) {
	if len(tokens) == 0 || node == nil {
		return false, nil
	}
	curr := unwrapAlias(node)
	tok := tokens[0]
	rest := tokens[1:]

	switch tok.kind {
	case tokWildcard:
		return false, fmt.Errorf("wildcard '*' is not supported in struct_patch delete")

	case tokKey:
		if curr.Kind != yaml.MappingNode {
			return false, nil
		}
		for i := 0; i+1 < len(curr.Content); i += 2 {
			if curr.Content[i].Value == tok.key {
				if len(rest) == 0 {
					curr.Content = append(curr.Content[:i], curr.Content[i+2:]...)
					return true, nil
				}
				return deleteYAMLNode(curr.Content[i+1], rest)
			}
		}
		return false, nil

	case tokIndex:
		if curr.Kind != yaml.SequenceNode {
			return false, nil
		}
		if tok.index < 0 || tok.index >= len(curr.Content) {
			return false, nil
		}
		if len(rest) == 0 {
			curr.Content = append(curr.Content[:tok.index], curr.Content[tok.index+1:]...)
			return true, nil
		}
		return deleteYAMLNode(curr.Content[tok.index], rest)

	default:
		return false, fmt.Errorf("unsupported path token")
	}
}

func encodeYAMLValueNode(val any, existing *yaml.Node) (*yaml.Node, error) {
	var n yaml.Node
	if err := n.Encode(val); err != nil {
		return nil, err
	}
	if existing != nil {
		n.HeadComment = existing.HeadComment
		n.LineComment = existing.LineComment
		n.FootComment = existing.FootComment
		if n.Kind == yaml.ScalarNode && existing.Kind == yaml.ScalarNode && n.Tag == "!!str" && existing.Style != 0 {
			n.Style = existing.Style
		}
	}
	return &n, nil
}

func unwrapAlias(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

func detectYAMLIndent(raw []byte) int {
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	for _, line := range lines {
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		spaces := 0
		for spaces < len(line) && line[spaces] == ' ' {
			spaces++
		}
		if spaces == 2 || spaces == 4 {
			return spaces
		}
	}
	return 2
}
