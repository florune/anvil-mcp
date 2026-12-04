package syntax

import (
	"strings"
	"testing"
)

// declLine renders "kind name start-end" for compact assertions.
func declLines(ds []Decl, depth int) []string {
	var out []string
	for _, d := range ds {
		out = append(out, strings.Repeat("  ", depth)+d.Kind+" "+d.Name+" "+itoa(d.StartLine)+"-"+itoa(d.EndLine))
		out = append(out, declLines(d.Children, depth+1)...)
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		return "-" + string(b)
	}
	return string(b)
}

func TestGoOutlineAndFindDecl(t *testing.T) {
	src := "package a\n\n// Guard protects paths.\ntype Guard struct {\n\troots []string\n}\n\n// Resolve resolves.\nfunc (g *Guard) Resolve(p string) (string, error) {\n\treturn p, nil\n}\n\nfunc helper() {}\n"
	ds, err := Outline("go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(declLines(ds, 0), "\n")
	want := "struct Guard 3-6\nmethod Resolve 8-11\nfunc helper 13-13"
	if got != want {
		t.Fatalf("go outline:\n%s\nwant:\n%s", got, want)
	}
	if ds[1].Receiver != "*Guard" || ds[1].Doc != "Resolve resolves." || !strings.Contains(ds[1].Signature, "Resolve(p string) (string, error)") {
		t.Errorf("method details: %+v", ds[1])
	}
	if m := FindDecl(ds, "Guard.Resolve"); len(m) != 1 || m[0].Name != "Resolve" {
		t.Errorf("FindDecl receiver-qualified: %+v", m)
	}
	if m := FindDecl(ds, "HELPER"); len(m) != 1 {
		t.Errorf("FindDecl case-insensitive fallback: %+v", m)
	}
	if m := FindDecl(ds, "nothing"); m != nil {
		t.Errorf("FindDecl miss: %+v", m)
	}
}

func TestLangForExt(t *testing.T) {
	for ext, want := range map[string]string{".cs": "csharp", ".TSX": "tsx", ".vue": "vue", ".hpp": "cpp", ".c": "c", ".txt": ""} {
		if got := LangForExt(ext); got != want {
			t.Errorf("LangForExt(%q) = %q, want %q", ext, got, want)
		}
	}
}
