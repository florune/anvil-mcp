//go:build cgo

package syntax

import (
	"errors"
	"regexp"
	"strings"
	"unsafe"

	ts "github.com/tree-sitter/go-tree-sitter"
	tscsharp "github.com/tree-sitter/tree-sitter-c-sharp/bindings/go"
	tsc "github.com/tree-sitter/tree-sitter-c/bindings/go"
	tscpp "github.com/tree-sitter/tree-sitter-cpp/bindings/go"
	tsjava "github.com/tree-sitter/tree-sitter-java/bindings/go"
	tsjs "github.com/tree-sitter/tree-sitter-javascript/bindings/go"
	tsphp "github.com/tree-sitter/tree-sitter-php/bindings/go"
	tspy "github.com/tree-sitter/tree-sitter-python/bindings/go"
	tsrust "github.com/tree-sitter/tree-sitter-rust/bindings/go"
	tsts "github.com/tree-sitter/tree-sitter-typescript/bindings/go"
)

func treeSitterAvailable() bool { return true }

// spec maps grammar node kinds to declaration kinds for one language.
type spec struct {
	lang  func() unsafe.Pointer
	kinds map[string]string
}

var jsKinds = map[string]string{
	"class_declaration": "class", "abstract_class_declaration": "class", "class": "class",
	"interface_declaration": "interface", "type_alias_declaration": "type", "enum_declaration": "enum",
	"function_declaration": "func", "generator_function_declaration": "func", "function_signature": "func",
	"method_definition": "method", "method_signature": "method", "abstract_method_signature": "method",
	"internal_module": "namespace", "module": "namespace",
	"variable_declarator": "func", // only when the value is a function (see declKind)
}

var specs = map[string]*spec{
	"csharp": {tscsharp.Language, map[string]string{
		"namespace_declaration": "namespace", "file_scoped_namespace_declaration": "namespace",
		"class_declaration": "class", "struct_declaration": "struct", "interface_declaration": "interface",
		"enum_declaration": "enum", "record_declaration": "record", "record_struct_declaration": "record",
		"method_declaration": "method", "constructor_declaration": "constructor", "destructor_declaration": "method",
		"property_declaration": "property", "delegate_declaration": "delegate", "event_declaration": "event",
		"operator_declaration": "method", "indexer_declaration": "property",
	}},
	"java": {tsjava.Language, map[string]string{
		"class_declaration": "class", "interface_declaration": "interface", "enum_declaration": "enum",
		"record_declaration": "record", "annotation_type_declaration": "interface",
		"method_declaration": "method", "constructor_declaration": "constructor",
	}},
	"javascript": {tsjs.Language, jsKinds},
	"typescript": {tsts.LanguageTypescript, jsKinds},
	"tsx":        {tsts.LanguageTSX, jsKinds},
	"python": {tspy.Language, map[string]string{
		"class_definition": "class", "function_definition": "func",
	}},
	"rust": {tsrust.Language, map[string]string{
		"function_item": "func", "function_signature_item": "func", "struct_item": "struct", "enum_item": "enum",
		"union_item": "struct", "trait_item": "trait", "impl_item": "impl", "mod_item": "mod",
		"type_item": "type", "macro_definition": "macro",
	}},
	"c": {tsc.Language, map[string]string{
		"function_definition": "func", "declaration": "func", "struct_specifier": "struct",
		"union_specifier": "struct", "enum_specifier": "enum", "type_definition": "type",
	}},
	"cpp": {tscpp.Language, map[string]string{
		"function_definition": "func", "declaration": "func", "field_declaration": "method",
		"struct_specifier": "struct", "class_specifier": "class", "union_specifier": "struct",
		"enum_specifier": "enum", "namespace_definition": "namespace", "type_definition": "type",
		"alias_declaration": "type",
	}},
	"php": {tsphp.LanguagePHP, map[string]string{
		"namespace_definition": "namespace", "class_declaration": "class", "interface_declaration": "interface",
		"trait_declaration": "trait", "enum_declaration": "enum", "function_definition": "func",
		"method_declaration": "method",
	}},
}

var containerKinds = map[string]bool{
	"class": true, "struct": true, "interface": true, "enum": true, "record": true,
	"trait": true, "impl": true, "namespace": true, "mod": true,
}

func tsSupports(lang string) bool { return specs[lang] != nil }

func parse(lang string, src []byte) (*ts.Parser, *ts.Tree, *spec, error) {
	sp := specs[lang]
	if sp == nil {
		return nil, nil, nil, ErrUnsupported
	}
	p := ts.NewParser()
	if err := p.SetLanguage(ts.NewLanguage(sp.lang())); err != nil {
		p.Close()
		return nil, nil, nil, err
	}
	tree := p.Parse(src, nil)
	if tree == nil {
		p.Close()
		return nil, nil, nil, errors.New("parse failed")
	}
	return p, tree, sp, nil
}

func tsOutline(lang string, src []byte) ([]Decl, error) {
	p, tree, sp, err := parse(lang, src)
	if err != nil {
		return nil, err
	}
	defer p.Close()
	defer tree.Close()
	return collect(tree.RootNode(), src, lang, sp, ""), nil
}

func startLine(n *ts.Node) int { return int(n.StartPosition().Row) + 1 }

func endLine(n *ts.Node) int {
	end := n.EndPosition()
	if end.Column == 0 && end.Row > n.StartPosition().Row {
		return int(end.Row) // ends at the very start of the next line
	}
	return int(end.Row) + 1
}

// collect walks children of n; declarations become entries (containers get
// their members as children); function bodies are not descended into.
func collect(n *ts.Node, src []byte, lang string, sp *spec, parentKind string) []Decl {
	var out []Decl
	count := n.NamedChildCount()
	for i := uint(0); i < count; i++ {
		c := n.NamedChild(i)
		if c == nil {
			continue
		}
		kind, ok := declKind(c, lang, sp, src, parentKind)
		if !ok {
			out = append(out, collect(c, src, lang, sp, parentKind)...)
			continue
		}
		if kind == "func" && containerKinds[parentKind] && parentKind != "namespace" && parentKind != "mod" {
			kind = "method"
		}
		name := declName(c, lang, src)
		d := Decl{
			Kind:      kind,
			Name:      name,
			Signature: signature(c, lang, src),
			Doc:       docComment(c, lang, src),
			StartLine: startLine(c),
			EndLine:   endLine(c),
			Exported:  exported(c, lang, src, name),
		}
		// impl blocks have no visibility of their own; interface and trait
		// members are public by definition.
		if kind == "impl" || parentKind == "interface" || parentKind == "trait" {
			d.Exported = true
		}
		if c.Kind() == "variable_declarator" {
			// Report the whole `const f = () => {...}` statement.
			if stmt := c.Parent(); stmt != nil {
				d.StartLine, d.EndLine = startLine(stmt), endLine(stmt)
				d.Signature = signature(stmt, lang, src)
			}
		}
		if containerKinds[kind] {
			d.Children = collect(c, src, lang, sp, kind)
		}
		out = append(out, d)
	}
	return out
}

func declKind(n *ts.Node, lang string, sp *spec, src []byte, parentKind string) (string, bool) {
	k := n.Kind()
	kind, ok := sp.kinds[k]
	if !ok {
		return "", false
	}
	switch k {
	case "variable_declarator":
		v := n.ChildByFieldName("value")
		if v == nil {
			return "", false
		}
		switch v.Kind() {
		case "arrow_function", "function_expression", "function", "generator_function":
			return "func", true
		}
		return "", false
	case "class":
		// JS class expressions: only when assigned (handled via variable_declarator) - skip bare ones.
		return "", false
	case "struct_specifier", "class_specifier", "union_specifier", "enum_specifier":
		if n.ChildByFieldName("body") == nil {
			return "", false // forward declaration or usage like `struct x *p`
		}
	case "declaration", "field_declaration":
		// Only function prototypes / method declarations.
		if !hasFunctionDeclarator(n) {
			return "", false
		}
	case "type_definition":
		// typedef struct {...} X: report the typedef.
	case "function_signature_item":
		if parentKind != "trait" {
			return "", false
		}
	}
	return kind, true
}

func hasFunctionDeclarator(n *ts.Node) bool {
	d := n.ChildByFieldName("declarator")
	for d != nil {
		if d.Kind() == "function_declarator" {
			return true
		}
		d = d.ChildByFieldName("declarator")
	}
	return false
}

// nameNode returns the node holding a declaration's name.
func nameNode(n *ts.Node, lang string) *ts.Node {
	switch n.Kind() {
	case "impl_item":
		return n.ChildByFieldName("type")
	case "function_definition", "declaration", "field_declaration", "type_definition":
		if lang == "c" || lang == "cpp" {
			d := n.ChildByFieldName("declarator")
			for d != nil {
				switch d.Kind() {
				case "identifier", "field_identifier", "type_identifier", "qualified_identifier",
					"destructor_name", "operator_name", "primitive_type":
					return d
				}
				next := d.ChildByFieldName("declarator")
				if next == nil {
					next = d.ChildByFieldName("name")
				}
				d = next
			}
			return nil
		}
	}
	if nn := n.ChildByFieldName("name"); nn != nil {
		return nn
	}
	return nil
}

func declName(n *ts.Node, lang string, src []byte) string {
	if n.Kind() == "impl_item" {
		name := ""
		if t := n.ChildByFieldName("type"); t != nil {
			name = t.Utf8Text(src)
		}
		if tr := n.ChildByFieldName("trait"); tr != nil {
			return tr.Utf8Text(src) + " for " + name
		}
		return name
	}
	if nn := nameNode(n, lang); nn != nil {
		return oneLine(nn.Utf8Text(src), 120)
	}
	if n.Kind() == "function_declaration" || n.Kind() == "class_declaration" {
		return "default"
	}
	return ""
}

var attributeKinds = map[string]bool{"attribute_list": true, "decorator": true, "attribute_item": true}

// signature is the declaration text up to its body, on one line.
func signature(n *ts.Node, lang string, src []byte) string {
	start := n.StartByte()
	for i := uint(0); i < n.ChildCount(); i++ {
		c := n.Child(i)
		if c != nil && attributeKinds[c.Kind()] {
			start = c.EndByte()
		}
	}
	end := n.EndByte()
	if b := n.ChildByFieldName("body"); b != nil && b.StartByte() > start {
		end = b.StartByte()
	} else if v := n.ChildByFieldName("value"); v != nil && n.Kind() == "variable_declarator" {
		// keep "f = (a, b) =>" but drop the function body
		if body := v.ChildByFieldName("body"); body != nil && body.StartByte() > start {
			end = body.StartByte()
		}
	} else if text := src[start:end]; len(text) > 0 {
		if i := strings.IndexByte(string(text), '\n'); i >= 0 {
			end = start + uint(i)
		}
	}
	if end <= start || int(end) > len(src) {
		return ""
	}
	s := strings.TrimSpace(string(src[start:end]))
	s = strings.TrimRight(s, "{:= ")
	return oneLine(s, 200)
}

func docComment(n *ts.Node, lang string, src []byte) string {
	if lang == "python" {
		if body := n.ChildByFieldName("body"); body != nil && body.NamedChildCount() > 0 {
			first := body.NamedChild(0)
			if first != nil && first.Kind() == "expression_statement" && first.NamedChildCount() > 0 && first.NamedChild(0).Kind() == "string" {
				return cleanDoc(first.NamedChild(0).Utf8Text(src))
			}
		}
		return ""
	}
	prev := n.PrevNamedSibling()
	if prev == nil || prev.Kind() != "comment" {
		return ""
	}
	if int(prev.EndPosition().Row)+1 < int(n.StartPosition().Row) {
		return "" // separated by a blank line
	}
	return cleanDoc(prev.Utf8Text(src))
}

var xmlTagRe = regexp.MustCompile(`</?[A-Za-z][^>]*>`)

func cleanDoc(s string) string {
	for _, line := range strings.Split(s, "\n") {
		l := strings.TrimSpace(line)
		l = strings.TrimLeft(l, "/*#!")
		l = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(l, "*/"), `"""`))
		l = strings.Trim(l, `"'`)
		l = strings.TrimSpace(xmlTagRe.ReplaceAllString(l, ""))
		if l != "" {
			return oneLine(l, 160)
		}
	}
	return ""
}

func exported(n *ts.Node, lang string, src []byte, name string) bool {
	modText := func() string {
		var b strings.Builder
		for i := uint(0); i < n.ChildCount(); i++ {
			c := n.Child(i)
			if c == nil {
				continue
			}
			switch c.Kind() {
			case "modifier", "modifiers", "visibility_modifier", "accessibility_modifier":
				b.WriteString(c.Utf8Text(src))
				b.WriteByte(' ')
			}
		}
		return b.String()
	}
	switch lang {
	case "csharp", "java":
		return strings.Contains(modText(), "public")
	case "php":
		m := modText()
		return !strings.Contains(m, "private") && !strings.Contains(m, "protected")
	case "rust":
		return strings.Contains(modText(), "pub")
	case "python":
		return !strings.HasPrefix(name, "_") || (strings.HasPrefix(name, "__") && strings.HasSuffix(name, "__"))
	case "javascript", "typescript", "tsx":
		if n.Kind() == "method_definition" || n.Kind() == "method_signature" {
			m := modText()
			return !strings.HasPrefix(name, "#") && !strings.Contains(m, "private") && !strings.Contains(m, "protected")
		}
		for p := n.Parent(); p != nil; p = p.Parent() {
			switch p.Kind() {
			case "export_statement":
				return true
			case "program", "statement_block", "class_body":
				return false
			}
		}
		return false
	case "c", "cpp":
		for i := uint(0); i < n.ChildCount(); i++ {
			if c := n.Child(i); c != nil && c.Kind() == "storage_class_specifier" && c.Utf8Text(src) == "static" {
				return false
			}
		}
		return true
	}
	return true
}

// ---------- symbols ----------

var identifierKinds = map[string]bool{
	"identifier": true, "type_identifier": true, "property_identifier": true, "field_identifier": true,
	"shorthand_property_identifier": true, "shorthand_property_identifier_pattern": true,
	"private_property_identifier": true, "namespace_identifier": true, "name": true,
	"constant": true, "statement_identifier": true,
}

var functionKinds = map[string]bool{"func": true, "method": true, "constructor": true}

func tsFindSymbol(lang string, src []byte, symbol string, ignoreCase bool) ([]SymbolHit, error) {
	p, tree, sp, err := parse(lang, src)
	if err != nil {
		return nil, err
	}
	defer p.Close()
	defer tree.Close()

	match := func(s string) bool {
		if ignoreCase {
			return strings.EqualFold(s, symbol)
		}
		return s == symbol
	}
	seen := map[[2]int]bool{}
	var hits []SymbolHit
	cur := tree.Walk()
	defer cur.Close()
	for {
		n := cur.Node()
		if n.ChildCount() == 0 && identifierKinds[n.Kind()] {
			if text := strings.TrimPrefix(n.Utf8Text(src), "$"); match(text) || match(n.Utf8Text(src)) {
				kind, in := classify(n, lang, sp, src)
				line := startLine(n)
				key := [2]int{line, map[string]int{"def": 0, "ref": 1}[kind]}
				if !seen[key] {
					seen[key] = true
					hits = append(hits, SymbolHit{Line: line, Kind: kind, In: in})
				}
			}
		}
		if cur.GotoFirstChild() {
			continue
		}
		for !cur.GotoNextSibling() {
			if !cur.GotoParent() {
				return hits, nil
			}
		}
	}
}

// classify decides def vs ref and the enclosing function for an identifier.
func classify(id *ts.Node, lang string, sp *spec, src []byte) (string, string) {
	kind := "ref"
	in := ""
	for p := id.Parent(); p != nil; p = p.Parent() {
		dk, isDecl := declKind(p, lang, sp, src, "")
		if !isDecl {
			continue
		}
		if kind == "ref" && in == "" {
			if nn := nameNode(p, lang); nn != nil && nn.StartByte() == id.StartByte() && nn.EndByte() == id.EndByte() {
				kind = "def"
				continue // the enclosing function is the parent of this declaration
			}
			if nn := nameNode(p, lang); nn != nil && nn.StartByte() <= id.StartByte() && id.EndByte() <= nn.EndByte() && nn.Kind() == "qualified_identifier" {
				kind = "def" // C++ out-of-line definition: Class::method
				continue
			}
		}
		if functionKinds[dk] && in == "" {
			label := dk
			if dk == "func" && p.Parent() != nil {
				for q := p.Parent(); q != nil; q = q.Parent() {
					if qk, ok := declKind(q, lang, sp, src, ""); ok && containerKinds[qk] && qk != "namespace" && qk != "mod" {
						label = "method"
						break
					}
				}
			}
			in = label + " " + declName(p, lang, src)
			break
		}
	}
	return kind, in
}
