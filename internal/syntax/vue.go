package syntax

import (
	"regexp"
	"strings"
)

var vueScriptRe = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script>`)
var vueLangRe = regexp.MustCompile(`(?i)\blang\s*=\s*["']?(ts|tsx|typescript|js|jsx)["']?`)

type vueBlock struct {
	lang       string
	src        []byte
	lineOffset int // lines before the block content
}

// vueBlocks extracts <script> / <script setup> blocks with their language.
func vueBlocks(src []byte) []vueBlock {
	var out []vueBlock
	for _, loc := range vueScriptRe.FindAllSubmatchIndex(src, -1) {
		attrs := string(src[loc[2]:loc[3]])
		lang := "javascript"
		if m := vueLangRe.FindStringSubmatch(attrs); m != nil {
			switch strings.ToLower(m[1]) {
			case "ts", "typescript":
				lang = "typescript"
			case "tsx":
				lang = "tsx"
			}
		}
		content := src[loc[4]:loc[5]]
		out = append(out, vueBlock{lang: lang, src: content, lineOffset: strings.Count(string(src[:loc[4]]), "\n")})
	}
	return out
}

func vueOutline(src []byte) ([]Decl, error) {
	if !treeSitterAvailable() {
		return nil, ErrUnsupported
	}
	var out []Decl
	for _, b := range vueBlocks(src) {
		decls, err := tsOutline(b.lang, b.src)
		if err != nil {
			return nil, err
		}
		shiftDecls(decls, b.lineOffset)
		out = append(out, decls...)
	}
	return out, nil
}

func vueFindSymbol(src []byte, symbol string, ignoreCase bool) ([]SymbolHit, error) {
	if !treeSitterAvailable() {
		return nil, ErrUnsupported
	}
	var out []SymbolHit
	for _, b := range vueBlocks(src) {
		hits, err := tsFindSymbol(b.lang, b.src, symbol, ignoreCase)
		if err != nil {
			return nil, err
		}
		for _, h := range hits {
			h.Line += b.lineOffset
			out = append(out, h)
		}
	}
	return out, nil
}

func shiftDecls(ds []Decl, off int) {
	for i := range ds {
		ds[i].StartLine += off
		ds[i].EndLine += off
		shiftDecls(ds[i].Children, off)
	}
}
