package structured

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
)

// patchOp is one change in a struct_patch call.
type patchOp struct {
	Op    string `json:"op" jsonschema:"set (default), delete or append (add to the end of an array; the array is created if missing)"`
	Path  string `json:"path" jsonschema:"Dot/bracket path, e.g. server.port, items[1].enabled, [\"a.b\"].c"`
	Value any    `json:"value,omitempty" jsonschema:"Value for set/append"`
}

type opResult struct {
	changed bool
	rewrite bool   // the file had to be re-serialized (TOML fallback)
	note    string // e.g. "nothing deleted"
}

// applyPatchOp applies one operation to src and verifies the result against the
// decoded-document oracle. Formats: json, yaml, toml, env.
func applyPatchOp(src []byte, format string, op patchOp) ([]byte, opResult, error) {
	kind := strings.ToLower(strings.TrimSpace(op.Op))
	if kind == "" {
		kind = "set"
	}
	if kind != "set" && kind != "delete" && kind != "append" {
		return nil, opResult{}, fmt.Errorf("unknown op %q (use set, delete or append)", op.Op)
	}
	tokens, err := parsePathExpr(op.Path)
	if err != nil {
		return nil, opResult{}, fmt.Errorf("invalid path: %v", err)
	}
	if len(tokens) == 0 {
		return nil, opResult{}, errors.New("path must not be empty")
	}
	val := normalizeValue(op.Value)

	if format == "env" {
		return applyEnvOp(src, kind, tokens, val)
	}

	doc, err := parseStructured(src, format)
	if err != nil {
		return nil, opResult{}, fmt.Errorf("parse %s: %v", format, err)
	}
	if doc == nil {
		doc = map[string]any{}
	}

	// For append, turn the op into "set the array to old+[value]" for the
	// oracle (and for formats without a surgical array insert).
	setVal := val
	appendExisting := false
	if kind == "append" {
		cur, found := evalQuery(doc, tokens)
		switch arr := cur.(type) {
		case []any:
			setVal = append(append([]any(nil), arr...), val)
			appendExisting = true
		case nil:
			_ = found // missing or explicit null: start a new array
			setVal = []any{val}
		default:
			return nil, opResult{}, fmt.Errorf("cannot append: %s is %s, not an array", op.Path, describe(cur))
		}
	}

	var expected any
	if kind == "delete" {
		updated, deleted, err := deleteQuery(doc, tokens)
		if err != nil {
			return nil, opResult{}, err
		}
		if !deleted {
			return src, opResult{note: fmt.Sprintf("nothing deleted: %q does not exist", op.Path)}, nil
		}
		expected = updated
	} else {
		updated, err := setQuery(doc, tokens, setVal)
		if err != nil {
			return nil, opResult{}, err
		}
		expected = updated
	}

	isDelete := kind == "delete"
	var out []byte
	switch format {
	case "json":
		if kind == "append" && appendExisting {
			out, err = appendJSONSurgical(src, tokens, val)
		} else {
			out, _, err = patchJSONSurgical(src, tokens, setVal, isDelete)
		}
		if err != nil {
			return nil, opResult{}, err
		}
		if ok, verr := semanticallyEqual(out, format, expected); verr != nil || !ok {
			return nil, opResult{}, fmt.Errorf("refusing to write: the in-place JSON edit did not produce the expected document (%v)", verr)
		}
	case "yaml":
		out, err = patchYAML(src, tokens, setVal, isDelete)
		if err != nil {
			return nil, opResult{}, err
		}
		if ok, verr := semanticallyEqual(out, format, expected); verr != nil || !ok {
			return nil, opResult{}, fmt.Errorf("refusing to write: the YAML edit did not produce the expected document (%v)", verr)
		}
	case "toml":
		out, err = patchTOMLSurgical(src, tokens, setVal, isDelete)
		if err == nil {
			if ok, _ := semanticallyEqual(out, format, expected); !ok {
				err = errTOMLFallback
			}
		}
		if err != nil {
			out, err = serializeStructured(expected, format)
			if err != nil {
				return nil, opResult{}, err
			}
			return out, opResult{changed: true, rewrite: true}, nil
		}
	default:
		return nil, opResult{}, fmt.Errorf("unsupported format %q", format)
	}
	return out, opResult{changed: !bytes.Equal(out, src)}, nil
}

// appendJSONSurgical inserts val as the last element of the array at tokens.
func appendJSONSurgical(orig []byte, tokens []pathToken, val any) ([]byte, error) {
	bom := []byte{}
	src := orig
	if bytes.HasPrefix(src, []byte{0xEF, 0xBB, 0xBF}) {
		bom, src = src[:3], src[3:]
	}
	doc, err := parseJSONDoc(src)
	if err != nil {
		return nil, err
	}
	node := doc.root
	for _, tok := range tokens {
		switch tok.kind {
		case tokKey:
			if node.kind != jsonObject {
				return nil, fmt.Errorf("cannot access key %q on non-object", tok.key)
			}
			var next *jsonNode
			for _, ch := range node.children {
				if ch.key == tok.key {
					next = ch.value
				}
			}
			if next == nil {
				return nil, fmt.Errorf("key %q not found", tok.key)
			}
			node = next
		case tokIndex:
			if node.kind != jsonArray || tok.index >= len(node.children) {
				return nil, fmt.Errorf("index [%d] out of range", tok.index)
			}
			node = node.children[tok.index].value
		default:
			return nil, errors.New("wildcards are not supported")
		}
	}
	if node.kind != jsonArray {
		return nil, errors.New("target is not an array")
	}
	edits, err := insertJSONChild(src, node, "", val, detectTextStyle(src))
	if err != nil {
		return nil, err
	}
	return joinBOM(bom, applyByteEdits(src, edits)), nil
}

// ---------- .env ----------

var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

func applyEnvOp(src []byte, kind string, tokens []pathToken, val any) ([]byte, opResult, error) {
	if len(tokens) != 1 || tokens[0].kind != tokKey || !envKeyRe.MatchString(tokens[0].key) {
		return nil, opResult{}, errors.New(".env files only have top-level KEY entries; path must be a single variable name")
	}
	if kind == "append" {
		return nil, opResult{}, errors.New("append is not supported for .env files")
	}
	key := tokens[0].key
	text := string(src)
	eol := "\n"
	if strings.Count(text, "\r\n")*2 >= strings.Count(text, "\n") && strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	lines := strings.SplitAfter(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	lineRe := regexp.MustCompile(`^(\s*(?:export\s+)?)` + regexp.QuoteMeta(key) + `(\s*=\s*)(.*?)(\r?\n)?$`)

	expectedMap := parseEnvFile(text)
	var out []string
	found := false
	for _, l := range lines {
		mt := lineRe.FindStringSubmatch(l)
		if mt == nil {
			out = append(out, l)
			continue
		}
		found = true
		if kind == "delete" {
			continue
		}
		out = append(out, mt[1]+key+mt[2]+encodeEnvValue(val, mt[3])+mt[4])
	}

	switch {
	case kind == "delete" && !found:
		return src, opResult{note: fmt.Sprintf("nothing deleted: %s is not defined", key)}, nil
	case kind == "delete":
		delete(expectedMap, key)
	case !found:
		if len(out) > 0 && !strings.HasSuffix(out[len(out)-1], "\n") {
			out[len(out)-1] += eol
		}
		out = append(out, key+"="+encodeEnvValue(val, "")+eol)
		expectedMap[key] = envString(val)
	default:
		expectedMap[key] = envString(val)
	}
	result := []byte(strings.Join(out, ""))
	if got := parseEnvFile(string(result)); !reflect.DeepEqual(got, expectedMap) {
		return nil, opResult{}, errors.New("refusing to write: the .env edit did not produce the expected variables")
	}
	return result, opResult{changed: !bytes.Equal(result, src)}, nil
}

func envString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	default:
		return fmt.Sprint(x)
	}
}

// encodeEnvValue renders a value, keeping the quote style of the old value
// where possible and quoting when the value needs it.
func encodeEnvValue(v any, old string) string {
	s := envString(v)
	old = strings.TrimSpace(old)
	needsQuote := s == "" || strings.ContainsAny(s, " \t#\"'\\\n\r=$`")
	if strings.HasPrefix(old, "'") && !strings.ContainsAny(s, "'\n\r") {
		return "'" + s + "'"
	}
	if strings.HasPrefix(old, "\"") || needsQuote {
		r := strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "\n", "\\n", "\r", "\\r", "\t", "\\t")
		return "\"" + r.Replace(s) + "\""
	}
	return s
}
