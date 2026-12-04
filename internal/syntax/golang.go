package syntax

import (
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"strings"
)

// goOutline uses go/ast (no cgo needed). Methods are listed at top level with
// their receiver, mirroring Go's own structure.
func goOutline(src []byte) ([]Decl, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "src.go", src, parser.ParseComments)
	if file == nil {
		return nil, err
	}
	line := func(p token.Pos) int { return fset.Position(p).Line }
	var out []Decl
	for _, d := range file.Decls {
		switch x := d.(type) {
		case *ast.FuncDecl:
			decl := Decl{Kind: "func", Name: x.Name.Name, StartLine: line(x.Pos()), EndLine: line(x.End()), Exported: x.Name.IsExported()}
			if x.Doc != nil {
				decl.StartLine = line(x.Doc.Pos())
				decl.Doc = firstDocLine(x.Doc.Text())
			}
			if x.Recv != nil && len(x.Recv.List) > 0 {
				decl.Kind = "method"
				decl.Receiver = exprString(fset, x.Recv.List[0].Type)
			}
			decl.Signature = oneLine("func "+recvPrefix(decl.Receiver)+x.Name.Name+strings.TrimPrefix(exprString(fset, x.Type), "func"), 200)
			out = append(out, decl)
		case *ast.GenDecl:
			if x.Tok != token.TYPE {
				continue
			}
			for _, spec := range x.Specs {
				ts := spec.(*ast.TypeSpec)
				kind := "type"
				switch ts.Type.(type) {
				case *ast.StructType:
					kind = "struct"
				case *ast.InterfaceType:
					kind = "interface"
				}
				decl := Decl{Kind: kind, Name: ts.Name.Name, StartLine: line(ts.Pos()), EndLine: line(ts.End()), Exported: ts.Name.IsExported()}
				if len(x.Specs) == 1 {
					decl.StartLine, decl.EndLine = line(x.Pos()), line(x.End())
				}
				doc := ts.Doc
				if doc == nil && len(x.Specs) == 1 {
					doc = x.Doc
				}
				if doc != nil {
					decl.Doc = firstDocLine(doc.Text())
					if len(x.Specs) == 1 {
						decl.StartLine = line(doc.Pos())
					}
				}
				out = append(out, decl)
			}
		}
	}
	return out, nil
}

func recvPrefix(r string) string {
	if r == "" {
		return ""
	}
	return "(" + r + ") "
}

func exprString(fset *token.FileSet, n any) string {
	var b strings.Builder
	_ = printer.Fprint(&b, fset, n)
	return b.String()
}

func firstDocLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return oneLine(s, 160)
}
