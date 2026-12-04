package structured

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// This file implements a byte-position-preserving JSON / JSONC parser and a
// surgical patcher on top of it. Unlike decode+re-encode, it only rewrites the
// bytes of the target value (or the inserted/removed member), so key order,
// indentation, inline formatting, comments and trailing commas all survive.

type jsonKind int

const (
	jsonObject jsonKind = iota
	jsonArray
	jsonScalar
)

// jsonChild is an object member or array element with its exact byte spans.
type jsonChild struct {
	key        string // object members only
	start      int    // member: offset of key's opening quote; element: value start
	keyEnd     int    // member: offset just past key's closing quote
	value      *jsonNode
	commaAfter int // offset of the comma following the value, or -1
}

type jsonNode struct {
	kind     jsonKind
	start    int // inclusive
	end      int // exclusive
	children []*jsonChild
}

type jsonDoc struct {
	src      []byte
	root     *jsonNode
	comments [][2]int // [start,end) of // and /* */ comments
}

type jsonParser struct {
	src      []byte
	pos      int
	comments [][2]int
}

// parseJSONDoc parses JSON with JSONC extensions (comments, trailing commas)
// and records exact byte positions. A leading UTF-8 BOM must be removed first.
func parseJSONDoc(src []byte) (*jsonDoc, error) {
	p := &jsonParser{src: src}
	if err := p.skipTrivia(); err != nil {
		return nil, err
	}
	if p.pos >= len(src) {
		return nil, errors.New("empty JSON document")
	}
	root, err := p.parseValue(0)
	if err != nil {
		return nil, err
	}
	if err := p.skipTrivia(); err != nil {
		return nil, err
	}
	if p.pos < len(src) {
		return nil, p.errorf("unexpected trailing content")
	}
	return &jsonDoc{src: src, root: root, comments: p.comments}, nil
}

func (p *jsonParser) errorf(format string, args ...any) error {
	line, col := 1, 1
	for i := 0; i < p.pos && i < len(p.src); i++ {
		if p.src[i] == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return fmt.Errorf("line %d col %d: %s", line, col, fmt.Sprintf(format, args...))
}

func (p *jsonParser) skipTrivia() error {
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			p.pos++
		case c == '/' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '/':
			start := p.pos
			for p.pos < len(p.src) && p.src[p.pos] != '\n' {
				p.pos++
			}
			end := p.pos
			if end > start && p.src[end-1] == '\r' {
				end--
			}
			p.comments = append(p.comments, [2]int{start, end})
		case c == '/' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '*':
			start := p.pos
			idx := bytes.Index(p.src[p.pos+2:], []byte("*/"))
			if idx < 0 {
				return p.errorf("unterminated block comment")
			}
			p.pos += 2 + idx + 2
			p.comments = append(p.comments, [2]int{start, p.pos})
		default:
			return nil
		}
	}
	return nil
}

const maxJSONDepth = 512

func (p *jsonParser) parseValue(depth int) (*jsonNode, error) {
	if depth > maxJSONDepth {
		return nil, p.errorf("nesting too deep")
	}
	if p.pos >= len(p.src) {
		return nil, p.errorf("unexpected end of input, expected a value")
	}
	switch c := p.src[p.pos]; {
	case c == '{':
		return p.parseContainer(depth, true)
	case c == '[':
		return p.parseContainer(depth, false)
	case c == '"':
		start := p.pos
		if err := p.scanString(); err != nil {
			return nil, err
		}
		return &jsonNode{kind: jsonScalar, start: start, end: p.pos}, nil
	default:
		start := p.pos
		for p.pos < len(p.src) && isJSONLiteralByte(p.src[p.pos]) {
			p.pos++
		}
		if p.pos == start {
			return nil, p.errorf("unexpected character %q", c)
		}
		if !json.Valid(p.src[start:p.pos]) {
			p.pos = start
			return nil, p.errorf("invalid literal %q", string(p.src[start:min(start+20, len(p.src))]))
		}
		return &jsonNode{kind: jsonScalar, start: start, end: p.pos}, nil
	}
}

func isJSONLiteralByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-' || c == '+' || c == '.'
}

func (p *jsonParser) scanString() error {
	// p.src[p.pos] == '"'
	p.pos++
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case '\\':
			p.pos += 2
		case '"':
			p.pos++
			return nil
		case '\n':
			return p.errorf("unterminated string")
		default:
			p.pos++
		}
	}
	return p.errorf("unterminated string")
}

func (p *jsonParser) parseContainer(depth int, isObject bool) (*jsonNode, error) {
	node := &jsonNode{kind: jsonArray, start: p.pos}
	closer := byte(']')
	if isObject {
		node.kind = jsonObject
		closer = '}'
	}
	p.pos++ // opening bracket
	for {
		if err := p.skipTrivia(); err != nil {
			return nil, err
		}
		if p.pos >= len(p.src) {
			return nil, p.errorf("unexpected end of input, expected %q", closer)
		}
		if p.src[p.pos] == closer {
			p.pos++
			node.end = p.pos
			return node, nil
		}
		if len(node.children) > 0 && node.children[len(node.children)-1].commaAfter < 0 {
			return nil, p.errorf("expected ',' or %q", closer)
		}

		child := &jsonChild{start: p.pos, commaAfter: -1}
		if isObject {
			if p.src[p.pos] != '"' {
				return nil, p.errorf("expected string key")
			}
			keyStart := p.pos
			if err := p.scanString(); err != nil {
				return nil, err
			}
			child.keyEnd = p.pos
			if err := json.Unmarshal(p.src[keyStart:p.pos], &child.key); err != nil {
				return nil, p.errorf("invalid key: %v", err)
			}
			if err := p.skipTrivia(); err != nil {
				return nil, err
			}
			if p.pos >= len(p.src) || p.src[p.pos] != ':' {
				return nil, p.errorf("expected ':' after key %q", child.key)
			}
			p.pos++
			if err := p.skipTrivia(); err != nil {
				return nil, err
			}
		}
		val, err := p.parseValue(depth + 1)
		if err != nil {
			return nil, err
		}
		child.value = val
		if err := p.skipTrivia(); err != nil {
			return nil, err
		}
		if p.pos < len(p.src) && p.src[p.pos] == ',' {
			child.commaAfter = p.pos
			p.pos++
		}
		node.children = append(node.children, child)
	}
}

// strictJSON returns a copy of the source with comments blanked out and
// trailing commas removed, so it can be decoded by encoding/json. Newlines are
// preserved so decoder error positions remain meaningful.
func (d *jsonDoc) strictJSON() []byte {
	out := make([]byte, len(d.src))
	copy(out, d.src)
	blank := func(a, b int) {
		for i := a; i < b; i++ {
			if out[i] != '\n' && out[i] != '\r' {
				out[i] = ' '
			}
		}
	}
	for _, c := range d.comments {
		blank(c[0], c[1])
	}
	var walk func(n *jsonNode)
	walk = func(n *jsonNode) {
		if n.kind == jsonScalar {
			return
		}
		for _, ch := range n.children {
			walk(ch.value)
		}
		if k := len(n.children); k > 0 && n.children[k-1].commaAfter >= 0 {
			c := n.children[k-1].commaAfter
			blank(c, c+1)
		}
	}
	walk(d.root)
	return out
}

// decodeJSONC decodes JSON or JSONC into generic Go values (numbers as json.Number).
func decodeJSONC(data []byte) (any, error) {
	doc, err := parseJSONDoc(data)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(doc.strictJSON()))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// ---- patching ----

type byteEdit struct {
	start, end int
	text       string
}

func applyByteEdits(src []byte, edits []byteEdit) []byte {
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].start > edits[j].start })
	out := append([]byte(nil), src...)
	for _, e := range edits {
		var buf bytes.Buffer
		buf.Grow(len(out) - (e.end - e.start) + len(e.text))
		buf.Write(out[:e.start])
		buf.WriteString(e.text)
		buf.Write(out[e.end:])
		out = buf.Bytes()
	}
	return out
}

type textStyle struct {
	eol    string
	indent string // one indentation unit
}

func detectTextStyle(src []byte) textStyle {
	st := textStyle{eol: "\n", indent: "  "}
	crlf := bytes.Count(src, []byte("\r\n"))
	lf := bytes.Count(src, []byte("\n"))
	if crlf > 0 && crlf*2 >= lf {
		st.eol = "\r\n"
	}
	best := 0
	for _, line := range bytes.Split(src, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		if line[0] == '\t' {
			st.indent = "\t"
			return st
		}
		n := 0
		for n < len(line) && line[n] == ' ' {
			n++
		}
		if n > 0 && n < len(line) && line[n] != '\r' && (best == 0 || n < best) {
			best = n
		}
	}
	if best > 0 && best <= 8 {
		st.indent = strings.Repeat(" ", best)
	}
	return st
}

func lineStartOf(src []byte, pos int) int {
	for pos > 0 && src[pos-1] != '\n' {
		pos--
	}
	return pos
}

// lineIndentAt returns the leading whitespace of the line containing pos.
func lineIndentAt(src []byte, pos int) string {
	ls := lineStartOf(src, pos)
	e := ls
	for e < len(src) && (src[e] == ' ' || src[e] == '\t') {
		e++
	}
	return string(src[ls:e])
}

// onlyBlankBefore reports whether pos is preceded only by spaces/tabs on its line.
func onlyBlankBefore(src []byte, pos int) bool {
	for i := pos - 1; i >= 0 && src[i] != '\n'; i-- {
		if src[i] != ' ' && src[i] != '\t' {
			return false
		}
	}
	return true
}

// restOfLineTrivia: if everything from pos to the end of the line is blanks
// and/or a comment, returns the offset of the line terminator ("\r\n" or "\n",
// or len(src)) and true.
func restOfLineTrivia(src []byte, pos int) (int, bool) {
	i := pos
	for i < len(src) {
		c := src[i]
		switch {
		case c == ' ' || c == '\t':
			i++
		case c == '\r' && i+1 < len(src) && src[i+1] == '\n':
			return i, true
		case c == '\n':
			return i, true
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
			if i > 0 && src[i-1] == '\r' {
				return i - 1, true
			}
			return i, true
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			idx := bytes.Index(src[i+2:], []byte("*/"))
			if idx < 0 {
				return 0, false
			}
			inner := src[i+2 : i+2+idx]
			if bytes.IndexByte(inner, '\n') >= 0 {
				return 0, false
			}
			i += 2 + idx + 2
		default:
			return 0, false
		}
	}
	return len(src), true
}

func afterLineTerminator(src []byte, pos int) int {
	if pos < len(src) && src[pos] == '\r' {
		pos++
	}
	if pos < len(src) && src[pos] == '\n' {
		pos++
	}
	return pos
}

func encodeJSONValue(v any, indent string, st textStyle) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	switch v.(type) {
	case map[string]any, []any:
		enc.SetIndent(indent, st.indent)
	}
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	s := strings.TrimRight(buf.String(), "\n")
	if st.eol != "\n" {
		s = strings.ReplaceAll(s, "\n", st.eol)
	}
	return s, nil
}

func encodeJSONCompact(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

// patchJSONSurgical sets or deletes the value at tokens, editing only the
// affected bytes. Returns (newBytes, changed, error). A UTF-8 BOM is preserved.
// Semantics match setQuery/deleteQuery: missing intermediate keys are created
// as objects, array indices must be in range, deleting a missing key is a no-op.
func patchJSONSurgical(orig []byte, tokens []pathToken, val any, isDelete bool) ([]byte, bool, error) {
	if len(tokens) == 0 {
		return nil, false, errors.New("query must not be empty")
	}
	for _, t := range tokens {
		if t.kind == tokWildcard {
			return nil, false, errors.New("wildcard '*' is not supported in struct_patch")
		}
	}

	bom := []byte{}
	src := orig
	if bytes.HasPrefix(src, []byte{0xEF, 0xBB, 0xBF}) {
		bom = src[:3]
		src = src[3:]
	}
	doc, err := parseJSONDoc(src)
	if err != nil {
		return nil, false, err
	}
	st := detectTextStyle(src)

	cur := doc.root
	for i, tok := range tokens {
		last := i == len(tokens)-1
		switch tok.kind {
		case tokKey:
			if cur.kind != jsonObject {
				return nil, false, fmt.Errorf("cannot access key %q on non-object", tok.key)
			}
			idx := -1
			for j := len(cur.children) - 1; j >= 0; j-- {
				if cur.children[j].key == tok.key {
					idx = j
					break
				}
			}
			if idx < 0 {
				if isDelete {
					return orig, false, nil
				}
				// Build the missing subtree from the remaining tokens.
				built := val
				for j := len(tokens) - 1; j > i; j-- {
					if tokens[j].kind != tokKey {
						return nil, false, fmt.Errorf("cannot index into missing array at key %q", tokens[j-1].key)
					}
					built = map[string]any{tokens[j].key: built}
				}
				edits, err := insertJSONChild(src, cur, tok.key, built, st)
				if err != nil {
					return nil, false, err
				}
				return joinBOM(bom, applyByteEdits(src, edits)), true, nil
			}
			if last {
				return finishJSONChild(bom, src, cur, idx, val, isDelete, st)
			}
			cur = cur.children[idx].value

		case tokIndex:
			if cur.kind != jsonArray {
				return nil, false, fmt.Errorf("cannot index [%d] on non-array", tok.index)
			}
			if tok.index < 0 || tok.index >= len(cur.children) {
				return nil, false, fmt.Errorf("array index %d out of range (length %d)", tok.index, len(cur.children))
			}
			if last {
				return finishJSONChild(bom, src, cur, tok.index, val, isDelete, st)
			}
			cur = cur.children[tok.index].value
		}
	}
	return nil, false, errors.New("unreachable")
}

func joinBOM(bom, body []byte) []byte {
	if len(bom) == 0 {
		return body
	}
	return append(append([]byte(nil), bom...), body...)
}

func finishJSONChild(bom, src []byte, parent *jsonNode, idx int, val any, isDelete bool, st textStyle) ([]byte, bool, error) {
	if isDelete {
		edits := deleteJSONChild(src, parent, idx)
		return joinBOM(bom, applyByteEdits(src, edits)), true, nil
	}
	target := parent.children[idx].value
	enc, err := encodeJSONValue(val, lineIndentAt(src, parent.children[idx].start), st)
	if err != nil {
		return nil, false, err
	}
	if string(src[target.start:target.end]) == enc {
		return joinBOM(bom, src), false, nil
	}
	out := applyByteEdits(src, []byteEdit{{start: target.start, end: target.end, text: enc}})
	return joinBOM(bom, out), true, nil
}

// insertJSONChild appends a new member (key != "" or parent is object) or element
// to parent, following the style of its existing children.
func insertJSONChild(src []byte, parent *jsonNode, key string, val any, st textStyle) ([]byteEdit, error) {
	isObject := parent.kind == jsonObject
	keyText := ""
	sep := ": "
	if isObject {
		kb, err := encodeJSONCompact(key)
		if err != nil {
			return nil, err
		}
		keyText = kb
	}

	n := len(parent.children)
	if n == 0 {
		ind := lineIndentAt(src, parent.start)
		childInd := ind + st.indent
		enc, err := encodeJSONValue(val, childInd, st)
		if err != nil {
			return nil, err
		}
		body := enc
		if isObject {
			body = keyText + sep + enc
		}
		text := string(src[parent.start:parent.start+1]) + st.eol + childInd + body + st.eol + ind + string(src[parent.end-1:parent.end])
		return []byteEdit{{start: parent.start, end: parent.end, text: text}}, nil
	}

	lastChild := parent.children[n-1]
	if isObject {
		raw := string(src[lastChild.keyEnd:lastChild.value.start])
		if !strings.ContainsAny(raw, "\n/") {
			sep = raw
		}
	}
	singleLine := bytes.IndexByte(src[parent.start:parent.end], '\n') < 0
	if singleLine {
		enc, err := encodeJSONCompact(val)
		if err != nil {
			return nil, err
		}
		body := enc
		if isObject {
			body = keyText + sep + enc
		}
		// Match the spacing used after existing commas (", " vs ",").
		gap := " "
		if n >= 2 && parent.children[n-2].commaAfter >= 0 {
			c := parent.children[n-2].commaAfter
			if c+1 < len(src) && src[c+1] != ' ' {
				gap = ""
			}
		}
		return []byteEdit{{start: lastChild.value.end, end: lastChild.value.end, text: "," + gap + body}}, nil
	}

	childInd := lineIndentAt(src, lastChild.start)
	enc, err := encodeJSONValue(val, childInd, st)
	if err != nil {
		return nil, err
	}
	body := enc
	if isObject {
		body = keyText + sep + enc
	}
	trailingComma := lastChild.commaAfter >= 0
	insertAt := lastChild.value.end
	if trailingComma {
		insertAt = lastChild.commaAfter + 1
	}
	if eolPos, ok := restOfLineTrivia(src, insertAt); ok && eolPos <= parent.end-1 {
		insertAt = eolPos
	}
	text := st.eol + childInd + body
	if trailingComma {
		text += ","
	}
	edits := []byteEdit{{start: insertAt, end: insertAt, text: text}}
	if !trailingComma {
		edits = append(edits, byteEdit{start: lastChild.value.end, end: lastChild.value.end, text: ","})
	}
	return edits, nil
}

// deleteJSONChild removes child idx from parent, cleaning up commas and,
// where the child occupies whole lines, the lines themselves.
func deleteJSONChild(src []byte, parent *jsonNode, idx int) []byteEdit {
	n := len(parent.children)
	child := parent.children[idx]
	if n == 1 {
		return []byteEdit{{start: parent.start + 1, end: parent.end - 1, text: ""}}
	}
	isLast := idx == n-1
	childEnd := child.value.end
	if child.commaAfter >= 0 {
		childEnd = child.commaAfter + 1
	}

	// Whole-line removal when the child sits on its own line(s).
	if onlyBlankBefore(src, child.start) {
		if eolPos, ok := restOfLineTrivia(src, childEnd); ok && eolPos < parent.end {
			edits := []byteEdit{{start: lineStartOf(src, child.start), end: afterLineTerminator(src, eolPos), text: ""}}
			if isLast && child.commaAfter < 0 {
				prev := parent.children[idx-1]
				if prev.commaAfter >= 0 {
					edits = append(edits, byteEdit{start: prev.commaAfter, end: prev.commaAfter + 1, text: ""})
				}
			}
			return edits
		}
	}

	if !isLast {
		return []byteEdit{{start: child.start, end: parent.children[idx+1].start, text: ""}}
	}
	prev := parent.children[idx-1]
	return []byteEdit{{start: prev.commaAfter, end: child.value.end, text: ""}}
}
