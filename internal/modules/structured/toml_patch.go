package structured

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// errTOMLFallback signals that a surgical TOML edit is not possible and the
// caller should fall back to a full re-serialization (with a warning).
var errTOMLFallback = errors.New("surgical TOML edit not supported for this change")

type tomlEntry struct {
	tokens     []pathToken
	lineStart  int
	valueStart int
	valueEnd   int
	lineEnd    int // just past the line terminator (or len(src))
}

type tomlSection struct {
	tokens       []pathToken // nil for the root section
	isArray      bool
	lineStart    int
	lastEntryEnd int // lineEnd of the last entry, or end of the header line
	hasEntries   bool
}

type tomlScan struct {
	src      []byte
	entries  []*tomlEntry
	sections []*tomlSection // sections[0] is the root
}

type tomlScanner struct {
	src []byte
	pos int
}

func scanTOML(src []byte) (*tomlScan, error) {
	s := &tomlScanner{src: src}
	root := &tomlSection{lastEntryEnd: -1}
	out := &tomlScan{src: src, sections: []*tomlSection{root}}
	cur := root
	arrayCounts := map[string]int{}

	for s.pos < len(src) {
		s.skipBlanks()
		if s.pos >= len(src) {
			break
		}
		c := src[s.pos]
		if c == '\r' || c == '\n' {
			s.pos++
			continue
		}
		if c == '#' {
			s.skipToEOL()
			continue
		}
		lineStart := lineStartOf(src, s.pos)
		if c == '[' {
			isArray := s.pos+1 < len(src) && src[s.pos+1] == '['
			if isArray {
				s.pos += 2
			} else {
				s.pos++
			}
			keys, err := s.parseKey()
			if err != nil {
				return nil, err
			}
			s.skipBlanks()
			if !s.consume(']') || (isArray && !s.consume(']')) {
				return nil, fmt.Errorf("malformed table header at offset %d", lineStart)
			}
			end, err := s.finishLine()
			if err != nil {
				return nil, err
			}
			var toks []pathToken
			for i, k := range keys {
				toks = append(toks, pathToken{kind: tokKey, key: k})
				joined := tokensString(toks)
				if i == len(keys)-1 && isArray {
					idx := arrayCounts[joined]
					arrayCounts[joined] = idx + 1
					toks = append(toks, pathToken{kind: tokIndex, index: idx})
					continue
				}
				if n, ok := arrayCounts[joined]; ok && n > 0 {
					toks = append(toks, pathToken{kind: tokIndex, index: n - 1})
				}
			}
			cur = &tomlSection{tokens: toks, isArray: isArray, lineStart: lineStart, lastEntryEnd: end}
			out.sections = append(out.sections, cur)
			continue
		}

		keys, err := s.parseKey()
		if err != nil {
			return nil, err
		}
		s.skipBlanks()
		if !s.consume('=') {
			return nil, fmt.Errorf("expected '=' at offset %d", s.pos)
		}
		s.skipBlanks()
		valueStart := s.pos
		if err := s.scanValue(); err != nil {
			return nil, err
		}
		valueEnd := s.pos
		end, err := s.finishLine()
		if err != nil {
			return nil, err
		}
		toks := append([]pathToken(nil), cur.tokens...)
		for _, k := range keys {
			toks = append(toks, pathToken{kind: tokKey, key: k})
		}
		out.entries = append(out.entries, &tomlEntry{tokens: toks, lineStart: lineStart, valueStart: valueStart, valueEnd: valueEnd, lineEnd: end})
		cur.lastEntryEnd = end
		cur.hasEntries = true
	}
	return out, nil
}

func (s *tomlScanner) skipBlanks() {
	for s.pos < len(s.src) && (s.src[s.pos] == ' ' || s.src[s.pos] == '\t') {
		s.pos++
	}
}

func (s *tomlScanner) skipToEOL() {
	for s.pos < len(s.src) && s.src[s.pos] != '\n' {
		s.pos++
	}
}

func (s *tomlScanner) consume(c byte) bool {
	if s.pos < len(s.src) && s.src[s.pos] == c {
		s.pos++
		return true
	}
	return false
}

// finishLine accepts trailing blanks and an optional comment, then the line
// terminator. Returns the offset just past the terminator.
func (s *tomlScanner) finishLine() (int, error) {
	s.skipBlanks()
	if s.pos < len(s.src) && s.src[s.pos] == '#' {
		s.skipToEOL()
	}
	if s.pos < len(s.src) && s.src[s.pos] == '\r' {
		s.pos++
	}
	if s.pos < len(s.src) {
		if s.src[s.pos] != '\n' {
			return 0, fmt.Errorf("unexpected content at offset %d", s.pos)
		}
		s.pos++
	}
	return s.pos, nil
}

func (s *tomlScanner) parseKey() ([]string, error) {
	var keys []string
	for {
		s.skipBlanks()
		if s.pos >= len(s.src) {
			return nil, errors.New("unexpected end of input in key")
		}
		switch s.src[s.pos] {
		case '"':
			start := s.pos
			if err := s.scanBasicString(); err != nil {
				return nil, err
			}
			var k string
			if err := json.Unmarshal(s.src[start:s.pos], &k); err != nil {
				return nil, errTOMLFallback
			}
			keys = append(keys, k)
		case '\'':
			start := s.pos
			if err := s.scanLiteralString(); err != nil {
				return nil, err
			}
			keys = append(keys, string(s.src[start+1:s.pos-1]))
		default:
			start := s.pos
			for s.pos < len(s.src) && isTOMLBareKeyByte(s.src[s.pos]) {
				s.pos++
			}
			if s.pos == start {
				return nil, fmt.Errorf("invalid key at offset %d", start)
			}
			keys = append(keys, string(s.src[start:s.pos]))
		}
		s.skipBlanks()
		if !s.consume('.') {
			return keys, nil
		}
	}
}

func isTOMLBareKeyByte(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-'
}

func (s *tomlScanner) scanBasicString() error {
	s.pos++ // opening quote
	for s.pos < len(s.src) {
		switch s.src[s.pos] {
		case '\\':
			s.pos += 2
		case '"':
			s.pos++
			return nil
		case '\n':
			return errors.New("unterminated string")
		default:
			s.pos++
		}
	}
	return errors.New("unterminated string")
}

func (s *tomlScanner) scanLiteralString() error {
	s.pos++
	idx := bytes.IndexAny(s.src[s.pos:], "'\n")
	if idx < 0 || s.src[s.pos+idx] != '\'' {
		return errors.New("unterminated literal string")
	}
	s.pos += idx + 1
	return nil
}

func (s *tomlScanner) scanMultiline(quote byte) error {
	delim := []byte{quote, quote, quote}
	s.pos += 3
	for s.pos < len(s.src) {
		if quote == '"' && s.src[s.pos] == '\\' {
			s.pos += 2
			continue
		}
		if bytes.HasPrefix(s.src[s.pos:], delim) {
			n := 0
			for s.pos+n < len(s.src) && s.src[s.pos+n] == quote && n < 5 {
				n++
			}
			s.pos += n
			return nil
		}
		s.pos++
	}
	return errors.New("unterminated multi-line string")
}

func (s *tomlScanner) scanString() error {
	c := s.src[s.pos]
	if bytes.HasPrefix(s.src[s.pos:], []byte{c, c, c}) {
		return s.scanMultiline(c)
	}
	if c == '"' {
		return s.scanBasicString()
	}
	return s.scanLiteralString()
}

func (s *tomlScanner) scanValue() error {
	if s.pos >= len(s.src) {
		return errors.New("missing value")
	}
	switch s.src[s.pos] {
	case '"', '\'':
		return s.scanString()
	case '[', '{':
		depth := 0
		for s.pos < len(s.src) {
			switch c := s.src[s.pos]; c {
			case '"', '\'':
				if err := s.scanString(); err != nil {
					return err
				}
				continue
			case '#':
				s.skipToEOL()
				continue
			case '[', '{':
				depth++
			case ']', '}':
				depth--
				if depth == 0 {
					s.pos++
					return nil
				}
			}
			s.pos++
		}
		return errors.New("unterminated array or inline table")
	default:
		start := s.pos
		for s.pos < len(s.src) {
			c := s.src[s.pos]
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '#' {
				break
			}
			s.pos++
		}
		// Datetimes may contain a single space between date and time.
		if s.pos+1 < len(s.src) && s.src[s.pos] == ' ' && s.pos-start == 10 && s.src[s.pos+1] >= '0' && s.src[s.pos+1] <= '9' {
			s.pos++
			for s.pos < len(s.src) {
				c := s.src[s.pos]
				if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '#' {
					break
				}
				s.pos++
			}
		}
		if s.pos == start {
			return errors.New("missing value")
		}
		return nil
	}
}

func tokensString(toks []pathToken) string {
	var b strings.Builder
	for _, t := range toks {
		switch t.kind {
		case tokKey:
			b.WriteString("\x00")
			b.WriteString(t.key)
		case tokIndex:
			b.WriteString("[")
			b.WriteString(strconv.Itoa(t.index))
			b.WriteString("]")
		}
	}
	return b.String()
}

func tokensEqual(a, b []pathToken) bool {
	return tokensString(a) == tokensString(b)
}

// encodeTOMLInline renders scalars and arrays of scalars in TOML syntax.
// origRaw (may be empty) is used to keep the literal-string quote style.
func encodeTOMLInline(v any, origRaw string) (string, bool) {
	switch x := v.(type) {
	case string:
		if strings.HasPrefix(origRaw, "'") && !strings.HasPrefix(origRaw, "'''") && isTOMLLiteralSafe(x) {
			return "'" + x + "'", true
		}
		return encodeTOMLBasicString(x), true
	case bool:
		return strconv.FormatBool(x), true
	case int64:
		return strconv.FormatInt(x, 10), true
	case int:
		return strconv.Itoa(x), true
	case float64:
		switch {
		case math.IsNaN(x):
			return "nan", true
		case math.IsInf(x, 1):
			return "inf", true
		case math.IsInf(x, -1):
			return "-inf", true
		}
		s := strconv.FormatFloat(x, 'g', -1, 64)
		if !strings.ContainsAny(s, ".eEn") {
			s += ".0"
		}
		return s, true
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			switch item.(type) {
			case map[string]any, []any, nil:
				return "", false
			}
			p, ok := encodeTOMLInline(item, "")
			if !ok {
				return "", false
			}
			parts = append(parts, p)
		}
		return "[" + strings.Join(parts, ", ") + "]", true
	default:
		return "", false
	}
}

func isTOMLLiteralSafe(s string) bool {
	for _, r := range s {
		if r == '\'' || (r < 0x20 && r != '\t') || r == 0x7f {
			return false
		}
	}
	return utf8.ValidString(s)
}

func encodeTOMLBasicString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func encodeTOMLKey(k string) string {
	if k == "" {
		return `""`
	}
	for i := 0; i < len(k); i++ {
		if !isTOMLBareKeyByte(k[i]) {
			return encodeTOMLBasicString(k)
		}
	}
	return k
}

// patchTOMLSurgical edits only the affected line(s) of a TOML document.
// Supported: replacing a scalar / scalar-array value, inserting a new key into
// an existing table (or the root), deleting a key line. Everything else returns
// errTOMLFallback. The caller must verify the result semantically.
func patchTOMLSurgical(orig []byte, tokens []pathToken, val any, isDelete bool) ([]byte, error) {
	bom := []byte{}
	src := orig
	if bytes.HasPrefix(src, []byte{0xEF, 0xBB, 0xBF}) {
		bom = src[:3]
		src = src[3:]
	}
	scan, err := scanTOML(src)
	if err != nil {
		return nil, errTOMLFallback
	}
	st := detectTextStyle(src)

	var entry *tomlEntry
	for _, e := range scan.entries {
		if tokensEqual(e.tokens, tokens) {
			entry = e
		}
	}

	if isDelete {
		if entry == nil {
			return nil, errTOMLFallback
		}
		return joinBOM(bom, applyByteEdits(src, []byteEdit{{start: entry.lineStart, end: entry.lineEnd}})), nil
	}

	if entry != nil {
		enc, ok := encodeTOMLInline(val, string(src[entry.valueStart:entry.valueEnd]))
		if !ok {
			return nil, errTOMLFallback
		}
		return joinBOM(bom, applyByteEdits(src, []byteEdit{{start: entry.valueStart, end: entry.valueEnd, text: enc}})), nil
	}

	// Insert a new key into an existing section.
	last := tokens[len(tokens)-1]
	if last.kind != tokKey {
		return nil, errTOMLFallback
	}
	enc, ok := encodeTOMLInline(val, "")
	if !ok {
		return nil, errTOMLFallback
	}
	parent := tokens[:len(tokens)-1]
	var sec *tomlSection
	for _, s := range scan.sections {
		if tokensEqual(s.tokens, parent) {
			sec = s
		}
	}
	if sec == nil {
		return nil, errTOMLFallback
	}

	line := encodeTOMLKey(last.key) + " = " + enc + st.eol
	if sec.tokens == nil && !sec.hasEntries {
		// Root without entries: insert before the first table header (or at EOF).
		if len(scan.sections) > 1 {
			at := scan.sections[1].lineStart
			return joinBOM(bom, applyByteEdits(src, []byteEdit{{start: at, end: at, text: line + st.eol}})), nil
		}
		return joinBOM(bom, appendLine(src, line, st)), nil
	}

	at := sec.lastEntryEnd
	indent := ""
	if sec.hasEntries {
		for _, e := range scan.entries {
			if e.lineEnd == sec.lastEntryEnd {
				indent = lineIndentAt(src, e.lineStart)
			}
		}
	}
	if at >= len(src) {
		return joinBOM(bom, appendLine(src, indent+line, st)), nil
	}
	return joinBOM(bom, applyByteEdits(src, []byteEdit{{start: at, end: at, text: indent + line}})), nil
}

func appendLine(src []byte, line string, st textStyle) []byte {
	out := append([]byte(nil), src...)
	if len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, st.eol...)
	}
	return append(out, line...)
}
