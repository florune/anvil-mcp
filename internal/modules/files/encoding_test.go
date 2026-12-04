package files

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestEncodingToolDetectAndConvert(t *testing.T) {
	m, root := newMod(t)
	put(t, filepath.Join(root, "src", "a.cs"), append([]byte{0xEF, 0xBB, 0xBF}, []byte("class A {}\r\n")...))
	put(t, filepath.Join(root, "src", "b.cs"), gbk(t, "// 中文\r\nclass B {}\r\n"))
	put(t, filepath.Join(root, "src", "c.cs"), utf16le(t, "class C {}\r\n"))
	put(t, filepath.Join(root, "src", "notes.md"), []byte("x\n"))
	put(t, filepath.Join(root, "src", "logo.png"), []byte{0x89, 'P', 'N', 'G', 0, 0})

	res, _, _ := m.handleEncodingTool(bg, nil, encodingToolInput{Path: "src", Glob: "*.cs"})
	out := decode[encodingToolOutput](t, res)
	if len(out.Files) != 3 || out.Summary["gbk, crlf"] != 1 || out.Summary["utf-16le (bom), crlf"] != 1 || out.Summary["utf-8 (bom), crlf"] != 1 || len(out.Hints) == 0 {
		t.Fatalf("detect: %+v", out)
	}

	// Preview conversion of everything to UTF-8 with BOM.
	res, _, _ = m.handleEncodingTool(bg, nil, encodingToolInput{Path: "src", Glob: "*.cs", Action: "convert", Encoding: "utf-8-bom"})
	out = decode[encodingToolOutput](t, res)
	if !out.DryRun || out.Changed != 2 {
		t.Fatalf("convert preview: %+v", out)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "src", "b.cs")); !bytes.Equal(b, gbk(t, "// 中文\r\nclass B {}\r\n")) {
		t.Fatal("dry run modified a file")
	}

	f := false
	res, _, _ = m.handleEncodingTool(bg, nil, encodingToolInput{Path: "src", Glob: "*.cs", Action: "convert", Encoding: "utf-8-bom", DryRun: &f})
	out = decode[encodingToolOutput](t, res)
	if out.Changed != 2 {
		t.Fatalf("convert: %+v", out)
	}
	want := append([]byte{0xEF, 0xBB, 0xBF}, []byte("// 中文\r\nclass B {}\r\n")...)
	if b, _ := os.ReadFile(filepath.Join(root, "src", "b.cs")); !bytes.Equal(b, want) {
		t.Fatalf("gbk -> utf-8-bom: %q", b)
	}

	// EOL only, single file.
	res, _, _ = m.handleEncodingTool(bg, nil, encodingToolInput{Path: "src/notes.md", Action: "convert", EOL: "crlf", DryRun: &f})
	decode[encodingToolOutput](t, res)
	if b, _ := os.ReadFile(filepath.Join(root, "src", "notes.md")); string(b) != "x\r\n" {
		t.Fatalf("eol convert: %q", b)
	}

	// Lossy file is refused.
	put(t, filepath.Join(root, "bad.txt"), append([]byte{0xEF, 0xBB, 0xBF}, 'a', 0xC3, 0x28))
	res, _, _ = m.handleEncodingTool(bg, nil, encodingToolInput{Path: "bad.txt", Action: "convert", Encoding: "gbk", DryRun: &f})
	out = decode[encodingToolOutput](t, res)
	if len(out.Files) != 1 || out.Files[0].Error == "" {
		t.Fatalf("lossy refusal: %+v", out)
	}
}
