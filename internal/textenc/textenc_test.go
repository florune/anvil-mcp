package textenc

import (
	"bytes"
	"errors"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
)

func gbkBytes(t *testing.T, s string) []byte {
	t.Helper()
	b, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func utf16Bytes(t *testing.T, s string, big bool, bom bool) []byte {
	t.Helper()
	endian := unicode.LittleEndian
	if big {
		endian = unicode.BigEndian
	}
	policy := unicode.IgnoreBOM
	if bom {
		policy = unicode.UseBOM
	}
	b, err := unicode.UTF16(endian, policy).NewEncoder().Bytes([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Corpus mirrors the real-world files that break PowerShell-based editing.
func corpus(t *testing.T) map[string]struct {
	data []byte
	enc  string
	bom  bool
	eol  string
	text string
} {
	const zh = "// 中文注释\r\nclass 示例 {}\r\n"
	return map[string]struct {
		data []byte
		enc  string
		bom  bool
		eol  string
		text string
	}{
		"ascii lf":       {[]byte("a\nb\n"), UTF8, false, EOLLF, "a\nb\n"},
		"utf8 crlf":      {[]byte("中文\r\nx\r\n"), UTF8, false, EOLCRLF, "中文\r\nx\r\n"},
		"utf8 bom crlf":  {append([]byte{0xEF, 0xBB, 0xBF}, []byte(zh)...), UTF8, true, EOLCRLF, zh},
		"gbk crlf":       {gbkBytes(t, zh), GBK, false, EOLCRLF, zh},
		"utf16le bom":    {utf16Bytes(t, zh, false, true), UTF16LE, true, EOLCRLF, zh},
		"utf16be bom":    {utf16Bytes(t, zh, true, true), UTF16BE, true, EOLCRLF, zh},
		"utf16le no bom": {utf16Bytes(t, "hello\r\nworld\r\n", false, false), UTF16LE, false, EOLCRLF, "hello\r\nworld\r\n"},
		"mixed eol":      {[]byte("a\r\nb\nc"), UTF8, false, EOLMixed, "a\r\nb\nc"},
		"no eol":         {[]byte("single"), UTF8, false, EOLNone, "single"},
		"empty":          {[]byte{}, UTF8, false, EOLNone, ""},
	}
}

func TestDecodeEncodeRoundTrip(t *testing.T) {
	for name, c := range corpus(t) {
		t.Run(name, func(t *testing.T) {
			text, info, err := Decode(c.data)
			if err != nil {
				t.Fatal(err)
			}
			if info.Encoding != c.enc || info.BOM != c.bom || info.EOL != c.eol || info.Lossy {
				t.Fatalf("info = %+v, want enc=%s bom=%v eol=%s", info, c.enc, c.bom, c.eol)
			}
			if text != c.text {
				t.Fatalf("text = %q, want %q", text, c.text)
			}
			back, err := Encode(text, info)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(back, c.data) {
				t.Fatalf("round trip mismatch:\n got %x\nwant %x", back, c.data)
			}
			if !RoundTrips(c.data) {
				t.Fatal("RoundTrips = false")
			}
		})
	}
}

func TestEditPreservesEncoding(t *testing.T) {
	orig := gbkBytes(t, "// 旧注释\r\nint x = 1;\r\n")
	text, info, err := Decode(orig)
	if err != nil {
		t.Fatal(err)
	}
	edited := bytes.Replace([]byte(text), []byte("旧注释"), []byte("新注释"), 1)
	out, err := Encode(string(edited), info)
	if err != nil {
		t.Fatal(err)
	}
	want := gbkBytes(t, "// 新注释\r\nint x = 1;\r\n")
	if !bytes.Equal(out, want) {
		t.Fatalf("got %x want %x", out, want)
	}
}

func TestBinaryAndLossy(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0, 0, 0, 0x0D, 'I', 'H', 'D', 'R'}
	if _, info, err := Decode(png); !errors.Is(err, ErrBinary) || info.Encoding != Binary {
		t.Fatalf("expected binary, got %+v %v", info, err)
	}
	// Invalid UTF-8 after a UTF-8 BOM cannot round-trip.
	bad := append([]byte{0xEF, 0xBB, 0xBF}, 0xC3, 0x28)
	if _, info, _ := Decode(bad); !info.Lossy {
		t.Fatalf("expected lossy, got %+v", info)
	}
	if RoundTrips(bad) {
		t.Fatal("lossy data must not round trip")
	}
	// A literal U+FFFD in valid UTF-8 is not a loss.
	if _, info, _ := Decode([]byte("x � y")); info.Lossy {
		t.Fatal("literal replacement char flagged as lossy")
	}
}

func TestEOLHelpers(t *testing.T) {
	if got := ToEOL("a\r\nb\nc", "\r\n"); got != "a\r\nb\r\nc" {
		t.Fatalf("ToEOL crlf = %q", got)
	}
	if got := ToEOL("a\r\nb\nc", "\n"); got != "a\nb\nc" {
		t.Fatalf("ToEOL lf = %q", got)
	}
	_, info, _ := Decode([]byte("a\r\nb\r\nc\n"))
	if info.PreferredEOL("\n") != "\r\n" {
		t.Fatal("majority crlf expected")
	}
	_, info, _ = Decode([]byte("single"))
	if info.PreferredEOL("\r\n") != "\r\n" {
		t.Fatal("default expected when no line endings")
	}
}

func TestParseName(t *testing.T) {
	for in, want := range map[string]Info{
		"utf8": {Encoding: UTF8}, "UTF-8-BOM": {Encoding: UTF8, BOM: true}, "cp936": {Encoding: GBK},
		"utf-16": {Encoding: UTF16LE, BOM: true}, "": {Encoding: UTF8},
	} {
		got, err := ParseName(in)
		if err != nil || got.Encoding != want.Encoding || got.BOM != want.BOM {
			t.Errorf("ParseName(%q) = %+v, %v", in, got, err)
		}
	}
	if _, err := ParseName("ebcdic"); err == nil {
		t.Error("expected error for unsupported encoding")
	}
}
