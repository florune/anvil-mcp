// Package textenc detects, decodes and re-encodes text files so tools can read
// and edit them without silently changing encoding, BOM or line endings —
// the classic Windows failure mode of PowerShell Set-Content/Out-File.
package textenc

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/unicode"
)

// Encoding names reported to callers.
const (
	UTF8    = "utf-8"
	UTF16LE = "utf-16le"
	UTF16BE = "utf-16be"
	GBK     = "gbk" // decoded/encoded as GB18030, a strict superset of GBK/CP936
	Binary  = "binary"
)

// Line ending styles.
const (
	EOLNone  = "none"
	EOLLF    = "lf"
	EOLCRLF  = "crlf"
	EOLMixed = "mixed"
)

// ErrBinary is returned when data looks like a binary file.
var ErrBinary = errors.New("file looks binary")

// Info describes how a file is encoded.
type Info struct {
	Encoding string `json:"encoding"`
	BOM      bool   `json:"bom"`
	EOL      string `json:"eol"`
	CRLF     int    `json:"-"`
	LF       int    `json:"-"` // bare \n (not part of \r\n)
	// Lossy is true when the bytes could not be decoded without replacement
	// characters; such files must not be rewritten.
	Lossy bool `json:"lossy,omitempty"`
}

// Label renders e.g. "utf-8 (bom), crlf".
func (i Info) Label() string {
	s := i.Encoding
	if i.BOM {
		s += " (bom)"
	}
	return s + ", " + i.EOL
}

var (
	bomUTF8    = []byte{0xEF, 0xBB, 0xBF}
	bomUTF16LE = []byte{0xFF, 0xFE}
	bomUTF16BE = []byte{0xFE, 0xFF}
)

const sniffLen = 8192

// Detect inspects raw bytes and returns their encoding info. EOL statistics are
// computed on the decoded text.
func Detect(data []byte) Info {
	_, info, _ := Decode(data)
	return info
}

// Decode converts raw file bytes into UTF-8 text without a BOM.
func Decode(data []byte) (string, Info, error) {
	var info Info
	var text string

	switch {
	case bytes.HasPrefix(data, bomUTF8):
		info = Info{Encoding: UTF8, BOM: true}
		body := data[3:]
		if !utf8.Valid(body) {
			info.Lossy = true
		}
		text = string(body)
	case bytes.HasPrefix(data, bomUTF16LE):
		info = Info{Encoding: UTF16LE, BOM: true}
		t, err := decodeWith(unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM), data[2:])
		if err != nil {
			return "", info, err
		}
		text = t
	case bytes.HasPrefix(data, bomUTF16BE):
		info = Info{Encoding: UTF16BE, BOM: true}
		t, err := decodeWith(unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM), data[2:])
		if err != nil {
			return "", info, err
		}
		text = t
	default:
		if enc := sniffUTF16(data); enc != "" {
			info = Info{Encoding: enc}
			endian := unicode.LittleEndian
			if enc == UTF16BE {
				endian = unicode.BigEndian
			}
			t, err := decodeWith(unicode.UTF16(endian, unicode.IgnoreBOM), data)
			if err != nil {
				return "", info, err
			}
			text = t
			break
		}
		if looksBinary(data) {
			return "", Info{Encoding: Binary}, ErrBinary
		}
		if utf8.Valid(data) {
			info = Info{Encoding: UTF8}
			text = string(data)
			break
		}
		info = Info{Encoding: GBK}
		t, err := decodeWith(simplifiedchinese.GB18030, data)
		if err != nil {
			return "", info, err
		}
		text = t
	}

	if strings.ContainsRune(text, utf8.RuneError) && !bytesContainRuneError(data, info) {
		info.Lossy = true
	}
	info.CRLF, info.LF = countEOL(text)
	info.EOL = classifyEOL(info.CRLF, info.LF)
	return text, info, nil
}

// bytesContainRuneError reports whether U+FFFD was literally present in the
// source (so its presence in the decoded text is not a decoding loss).
func bytesContainRuneError(data []byte, info Info) bool {
	switch info.Encoding {
	case UTF8, GBK:
		return bytes.Contains(data, []byte("\xEF\xBF\xBD"))
	case UTF16LE:
		return bytes.Contains(data, []byte{0xFD, 0xFF})
	case UTF16BE:
		return bytes.Contains(data, []byte{0xFF, 0xFD})
	}
	return false
}

func decodeWith(enc encoding.Encoding, data []byte) (string, error) {
	out, err := enc.NewDecoder().Bytes(data)
	if err != nil {
		return "", fmt.Errorf("decode: %w", err)
	}
	return string(out), nil
}

// sniffUTF16 detects BOM-less UTF-16 by the distribution of zero bytes, which
// is very characteristic for mostly-ASCII text.
func sniffUTF16(data []byte) string {
	n := min(len(data), sniffLen)
	n -= n % 2
	if n < 4 {
		return ""
	}
	var evenZero, oddZero int
	for i := 0; i < n; i += 2 {
		if data[i] == 0 {
			evenZero++
		}
		if data[i+1] == 0 {
			oddZero++
		}
	}
	pairs := n / 2
	switch {
	case oddZero*10 >= pairs*4 && evenZero*10 < pairs:
		return UTF16LE
	case evenZero*10 >= pairs*4 && oddZero*10 < pairs:
		return UTF16BE
	}
	return ""
}

func looksBinary(data []byte) bool {
	n := min(len(data), sniffLen)
	if bytes.IndexByte(data[:n], 0) >= 0 {
		return true
	}
	ctrl := 0
	for _, c := range data[:n] {
		if c < 0x09 || (c > 0x0D && c < 0x20 && c != 0x1B) {
			ctrl++
		}
	}
	return n > 0 && ctrl*100/n > 10
}

func countEOL(text string) (crlf, lf int) {
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			if i > 0 && text[i-1] == '\r' {
				crlf++
			} else {
				lf++
			}
		}
	}
	return crlf, lf
}

func classifyEOL(crlf, lf int) string {
	switch {
	case crlf == 0 && lf == 0:
		return EOLNone
	case lf == 0:
		return EOLCRLF
	case crlf == 0:
		return EOLLF
	default:
		return EOLMixed
	}
}

// PreferredEOL returns the line terminator new lines should use: the majority
// style of the file, falling back to def ("\n" or "\r\n") when there is none.
func (i Info) PreferredEOL(def string) string {
	switch {
	case i.CRLF > i.LF:
		return "\r\n"
	case i.LF > i.CRLF:
		return "\n"
	case i.CRLF > 0:
		return "\r\n"
	}
	return def
}

// ToEOL rewrites all line endings in text to eol ("\n" or "\r\n").
func ToEOL(text, eol string) string {
	t := strings.ReplaceAll(text, "\r\n", "\n")
	if eol == "\r\n" {
		t = strings.ReplaceAll(t, "\n", "\r\n")
	}
	return t
}

// Encode converts UTF-8 text back into the encoding described by info,
// re-adding a BOM when info.BOM is set. Line endings are not touched.
func Encode(text string, info Info) ([]byte, error) {
	var body []byte
	switch info.Encoding {
	case UTF8, "":
		body = []byte(text)
		if info.BOM {
			return append(append([]byte(nil), bomUTF8...), body...), nil
		}
		return body, nil
	case UTF16LE, UTF16BE:
		endian := unicode.LittleEndian
		bom := bomUTF16LE
		if info.Encoding == UTF16BE {
			endian = unicode.BigEndian
			bom = bomUTF16BE
		}
		out, err := unicode.UTF16(endian, unicode.IgnoreBOM).NewEncoder().Bytes([]byte(text))
		if err != nil {
			return nil, fmt.Errorf("encode %s: %w", info.Encoding, err)
		}
		if info.BOM {
			return append(append([]byte(nil), bom...), out...), nil
		}
		return out, nil
	case GBK:
		out, err := simplifiedchinese.GB18030.NewEncoder().Bytes([]byte(text))
		if err != nil {
			return nil, fmt.Errorf("encode gbk: %w", err)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("cannot encode text as %q", info.Encoding)
	}
}

// RoundTrips reports whether decoding and re-encoding data reproduces it
// byte-for-byte. Editing tools should refuse files that do not round-trip.
func RoundTrips(data []byte) bool {
	text, info, err := Decode(data)
	if err != nil || info.Lossy {
		return false
	}
	back, err := Encode(text, info)
	return err == nil && bytes.Equal(back, data)
}

// ParseName maps user-facing names ("utf8", "utf-8-bom", "gb2312", "cp936",
// "utf16") to an Info with Encoding/BOM set.
func ParseName(name string) (Info, error) {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.ReplaceAll(n, "_", "-")
	switch n {
	case "", "utf-8", "utf8":
		return Info{Encoding: UTF8}, nil
	case "utf-8-bom", "utf8-bom", "utf-8bom", "utf8bom", "utf-8-sig":
		return Info{Encoding: UTF8, BOM: true}, nil
	case "utf-16", "utf16", "utf-16le", "utf16le", "unicode":
		return Info{Encoding: UTF16LE, BOM: true}, nil
	case "utf-16be", "utf16be":
		return Info{Encoding: UTF16BE, BOM: true}, nil
	case "gbk", "gb2312", "gb18030", "cp936", "ansi":
		return Info{Encoding: GBK}, nil
	}
	return Info{}, fmt.Errorf("unsupported encoding %q (supported: utf-8, utf-8-bom, utf-16le, utf-16be, gbk)", name)
}
