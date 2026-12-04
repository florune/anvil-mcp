package execops

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/florune/anvil-mcp/internal/textenc"
)

// headTail captures the first headMax and last tailMax bytes of a stream with
// bounded memory, counting everything written.
type headTail struct {
	mu      sync.Mutex
	headMax int
	tailMax int
	head    []byte
	tail    []byte // ring buffer contents in order once full
	total   int64
}

func newHeadTail(headMax, tailMax int) *headTail {
	return &headTail{headMax: headMax, tailMax: tailMax}
}

func (h *headTail) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := len(p)
	h.total += int64(n)
	if room := h.headMax - len(h.head); room > 0 {
		take := min(room, len(p))
		h.head = append(h.head, p[:take]...)
		p = p[take:]
	}
	if len(p) == 0 {
		return n, nil
	}
	h.tail = append(h.tail, p...)
	if over := len(h.tail) - h.tailMax; over > 0 {
		h.tail = append(h.tail[:0:0], h.tail[over:]...)
	}
	return n, nil
}

// snapshot returns head bytes, tail bytes, total bytes and whether bytes were dropped.
func (h *headTail) snapshot() (head, tail []byte, total int64, dropped bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	head = append([]byte(nil), h.head...)
	tail = append([]byte(nil), h.tail...)
	return head, tail, h.total, h.total > int64(len(h.head)+len(h.tail))
}

var (
	ansiCSI = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	ansiOSC = regexp.MustCompile(`\x1b\][^\x07\x1b]*(\x07|\x1b\\)`)
	ansiOne = regexp.MustCompile(`\x1b[@-Z\\-_]`)
)

// decodeOutput turns raw console bytes into clean UTF-8 text: detects UTF-16
// and GBK (the usual Chinese Windows console code page), strips ANSI escape
// sequences and collapses carriage-return progress redraws.
func decodeOutput(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	var s string
	if utf8.Valid(b) {
		s = string(b)
	} else if text, _, err := textenc.Decode(b); err == nil {
		s = text
	} else {
		s = strings.ToValidUTF8(string(b), "�")
	}
	s = ansiOSC.ReplaceAllString(s, "")
	s = ansiCSI.ReplaceAllString(s, "")
	s = ansiOne.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if strings.Contains(s, "\r") {
		lines := strings.Split(s, "\n")
		for i, l := range lines {
			if j := strings.LastIndex(strings.TrimRight(l, "\r"), "\r"); j >= 0 {
				lines[i] = l[j+1:]
			} else {
				lines[i] = strings.TrimRight(l, "\r")
			}
		}
		s = strings.Join(lines, "\n")
	}
	return s
}

// renderStream formats one captured stream for the model.
func renderStream(name string, h *headTail) string {
	head, tail, total, dropped := h.snapshot()
	if total == 0 {
		return ""
	}
	var b strings.Builder
	if !dropped {
		text := strings.TrimRight(decodeOutput(append(head, tail...)), "\n")
		fmt.Fprintf(&b, "--- %s (%d lines) ---\n%s\n", name, strings.Count(text, "\n")+1, text)
		return b.String()
	}
	headText := decodeOutput(head)
	if i := strings.LastIndexByte(headText, '\n'); i >= 0 {
		headText = headText[:i] // drop the partial last line
	}
	tailText := decodeOutput(trimToRuneStart(tail))
	if i := strings.IndexByte(tailText, '\n'); i >= 0 {
		tailText = tailText[i+1:] // drop the partial first line
	}
	omitted := total - int64(len(head)) - int64(len(tail))
	fmt.Fprintf(&b, "--- %s (%s total; showing the start and the end) ---\n", name, humanBytes(total))
	b.WriteString(strings.TrimRight(headText, "\n"))
	fmt.Fprintf(&b, "\n... [%s omitted] ...\n", humanBytes(omitted+int64(len(head)-len(headText))))
	b.WriteString(strings.TrimRight(tailText, "\n"))
	b.WriteByte('\n')
	return b.String()
}

func trimToRuneStart(b []byte) []byte {
	i := 0
	for i < len(b) && i < 4 && !utf8.RuneStart(b[i]) {
		i++
	}
	return b[i:]
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d bytes", n)
	}
}
