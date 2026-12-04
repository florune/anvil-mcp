package execops

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"unicode/utf16"
)

// hardDenied programs are refused even when the allowlist is "*".
var hardDenied = map[string]bool{
	"format": true, "diskpart": true, "bcdedit": true, "shutdown": true, "vssadmin": true,
	"cipher": true, "takeown": true, "fsutil": true, "bootrec": true, "mkfs": true, "dd": true,
}

// deniedScript patterns are refused in shell scripts.
var deniedScript = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\bformat(\.com)?\s+[a-z]:`),
	regexp.MustCompile(`(?i)\b(diskpart|bcdedit|vssadmin|bootrec|shutdown)\b`),
	regexp.MustCompile(`(?i)\b(remove-item|rm|rmdir|rd|del|erase)\b[^\n|;&]*\s['"]?[a-z]:[\\/]?['"]?(\s|$)`),
	regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*f?[a-z]*\s+/(\s|$)`),
	regexp.MustCompile(`(?i)\breg(\.exe)?\s+delete\s+hk(lm|ey_local_machine)`),
	regexp.MustCompile(`(?i)\b(stop-computer|restart-computer|clear-disk|format-volume|remove-partition)\b`),
}

type resolvedCommand struct {
	exe        string
	args       []string
	rawCmdLine string // Windows: exact command line (used for cmd.exe)
	display    string
	parsedFrom string // set when a whole command line was split automatically
}

func (m *Module) allowed(name string) bool {
	for _, a := range m.cfg.Allow {
		a = strings.ToLower(strings.TrimSpace(a))
		if a == "*" || a == name {
			return true
		}
	}
	return false
}

func programKey(exe string) string {
	base := strings.ToLower(filepath.Base(exe))
	return strings.TrimSuffix(base, strings.ToLower(filepath.Ext(base)))
}

// resolve turns tool input into an executable and arguments, enforcing the
// allowlist. cwd must already be validated.
func (m *Module) resolve(in runInput, cwd string) (*resolvedCommand, error, []string) {
	command := strings.TrimSpace(in.Command)
	if command == "" {
		return nil, errors.New("command is required"), []string{"e.g. {command: \"git\", args: [\"status\"]}"}
	}
	if sh := strings.ToLower(strings.TrimSpace(in.Shell)); sh != "" {
		return m.resolveShell(sh, command)
	}

	args := append([]string(nil), in.Args...)
	rc := &resolvedCommand{}
	if len(args) == 0 && strings.ContainsAny(command, " \t") && !fileExists(command) && !fileExists(filepath.Join(cwd, command)) {
		parts, err := splitCommandLine(command)
		if err != nil {
			return nil, err, []string{"pass the program in command and each argument as a separate item in args"}
		}
		if shellSyntax(command) {
			return nil, fmt.Errorf("command contains shell syntax (pipes, redirection, &&, ;) which is not interpreted without a shell"),
				[]string{"run the steps as separate run_command calls", "or set shell: \"pwsh\" (if exec.allow_shell is enabled in config)"}
		}
		command, args = parts[0], parts[1:]
		rc.parsedFrom = in.Command
	}

	exe, err := lookProgram(command, cwd)
	if err != nil {
		hints := []string{"check that the program is installed and on PATH"}
		if near := m.nearAllowed(programKey(command)); len(near) > 0 {
			hints = append(hints, "similar allowed programs: "+strings.Join(near, ", "))
		}
		return nil, fmt.Errorf("program %q not found: %v", command, err), hints
	}
	key := programKey(exe)
	if hardDenied[key] {
		return nil, fmt.Errorf("program %q is never allowed", key), nil
	}
	if !m.allowed(key) {
		return nil, fmt.Errorf("program %q is not in the exec.allow list", key),
			[]string{fmt.Sprintf("ask the user to add %q to exec.allow in config.yaml if it is needed", key)}
	}
	rc.exe = exe
	rc.args = args
	rc.display = displayCommand(key, args)
	return rc, nil, nil
}

func (m *Module) resolveShell(shell, script string) (*resolvedCommand, error, []string) {
	if !m.cfg.AllowShell {
		return nil, errors.New("shell mode is disabled (exec.allow_shell: false)"),
			[]string{"run the program directly: {command: \"git\", args: [\"log\", \"-5\"]}", "split pipelines into separate run_command calls"}
	}
	for _, re := range deniedScript {
		if re.MatchString(script) {
			return nil, fmt.Errorf("script refused: it matches a destructive pattern (%s)", re.String()), nil
		}
	}
	switch shell {
	case "pwsh", "powershell", "ps":
		exe, err := exec.LookPath("pwsh")
		if err != nil || shell == "powershell" {
			if p, err2 := exec.LookPath("powershell"); err2 == nil {
				exe = p
			} else if err != nil {
				return nil, errors.New("neither pwsh nor powershell was found on PATH"), nil
			}
		}
		prefix := "$ProgressPreference='SilentlyContinue'; [Console]::OutputEncoding=[Text.Encoding]::UTF8; $OutputEncoding=[Text.Encoding]::UTF8; "
		return &resolvedCommand{
			exe:     exe,
			args:    []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand", encodePS(prefix + script)},
			display: programKey(exe) + " -Command " + oneLine(script),
		}, nil, nil
	case "cmd":
		exe, err := exec.LookPath("cmd")
		if err != nil {
			return nil, err, nil
		}
		return &resolvedCommand{
			exe:        exe,
			rawCmdLine: `cmd.exe /d /s /c "` + script + `"`,
			display:    "cmd /c " + oneLine(script),
		}, nil, nil
	}
	return nil, fmt.Errorf("unknown shell %q", shell), []string{"use pwsh, powershell or cmd"}
}

// encodePS encodes a script for powershell -EncodedCommand (base64 UTF-16LE),
// which sidesteps every quoting/escaping problem.
func encodePS(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, len(u)*2)
	for i, c := range u {
		b[2*i] = byte(c)
		b[2*i+1] = byte(c >> 8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

func lookProgram(name, cwd string) (string, error) {
	if strings.ContainsAny(name, `/\`) || filepath.IsAbs(name) {
		p := name
		if !filepath.IsAbs(p) {
			p = filepath.Join(cwd, p)
		}
		if fileExists(p) {
			return p, nil
		}
		if runtime.GOOS == "windows" && filepath.Ext(p) == "" {
			for _, ext := range pathExts() {
				if fileExists(p + ext) {
					return p + ext, nil
				}
			}
		}
		return "", os.ErrNotExist
	}
	return exec.LookPath(name)
}

func pathExts() []string {
	v := os.Getenv("PATHEXT")
	if v == "" {
		return []string{".com", ".exe", ".bat", ".cmd"}
	}
	var out []string
	for _, e := range strings.Split(strings.ToLower(v), ";") {
		if e != "" {
			out = append(out, e)
		}
	}
	return out
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func (m *Module) nearAllowed(name string) []string {
	type c struct {
		n string
		d int
	}
	var cs []c
	for _, a := range m.cfg.Allow {
		if d := levenshtein(strings.ToLower(a), name); d <= 2 {
			cs = append(cs, c{a, d})
		}
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].d < cs[j].d })
	var out []string
	for i := 0; i < len(cs) && i < 3; i++ {
		out = append(out, cs[i].n)
	}
	return out
}

func shellSyntax(s string) bool {
	inQ := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQ != 0 {
			if c == inQ {
				inQ = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			inQ = c
		case '|', '>', '<', ';', '&', '`':
			return true
		}
	}
	return false
}

// splitCommandLine splits a command line on whitespace, honoring double and
// single quotes (no other escaping), like a user would type it.
func splitCommandLine(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inQ := byte(0)
	has := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inQ != 0:
			if c == inQ {
				inQ = 0
			} else {
				cur.WriteByte(c)
			}
		case c == '"' || c == '\'':
			inQ = c
			has = true
		case c == ' ' || c == '\t':
			if has || cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteByte(c)
		}
	}
	if inQ != 0 {
		return nil, errors.New("unbalanced quotes in command")
	}
	if has || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	if len(out) == 0 {
		return nil, errors.New("empty command")
	}
	return out, nil
}

func displayCommand(key string, args []string) string {
	parts := []string{key}
	for _, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\"'") {
			a = `"` + strings.ReplaceAll(a, `"`, `\"`) + `"`
		}
		parts = append(parts, a)
	}
	return oneLine(strings.Join(parts, " "))
}

func oneLine(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", " ⏎ ")
	if len(s) > 300 {
		s = s[:300] + "…"
	}
	return s
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}
