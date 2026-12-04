package execops

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var helperExe string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "anvil-exec-helper")
	if err != nil {
		panic(err)
	}
	name := "helper"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	helperExe = filepath.Join(dir, name)
	if out, err := exec.Command("go", "build", "-o", helperExe, "./testdata/helper").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func newExecMod(t *testing.T, mutate func(*config.ExecConfig)) (*Module, string) {
	t.Helper()
	root := t.TempDir()
	g, err := security.NewGuard([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	g.SetBase(root)
	cfg := config.Default().Exec
	cfg.Enabled = true
	cfg.Allow = append(cfg.Allow, "helper", "cmd", "pwsh", "powershell")
	if mutate != nil {
		mutate(&cfg)
	}
	return New(cfg, config.Default().Security, g), root
}

func run(t *testing.T, m *Module, in runInput) (string, bool) {
	t.Helper()
	res, _, _ := m.handleRun(context.Background(), nil, in)
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

func TestArgsPassedVerbatim(t *testing.T) {
	m, _ := newExecMod(t, nil)
	args := []string{"a b", `quote"inside`, "$HOME", "中文参数", "", `C:\path with\spaces\`, "&|<>^%"}
	out, isErr := run(t, m, runInput{Command: helperExe, Args: append([]string{"args"}, args...)})
	if isErr {
		t.Fatal(out)
	}
	body := out[strings.Index(out, "--- stdout"):]
	body = body[strings.Index(body, "\n")+1:]
	line := strings.TrimSpace(body[:strings.Index(body, "\n")])
	var got []string
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatalf("bad json %q: %v\n%s", line, err, out)
	}
	if strings.Join(got, "\x00") != strings.Join(args, "\x00") {
		t.Fatalf("args changed:\n got %q\nwant %q", got, args)
	}
	if !strings.Contains(out, "exit 0") {
		t.Fatalf("missing exit code:\n%s", out)
	}
}

func TestCommandLineAutoSplitAndShellSyntax(t *testing.T) {
	m, _ := newExecMod(t, nil)
	out, isErr := run(t, m, runInput{Command: `"` + helperExe + `" args one 'two three'`})
	if isErr || !strings.Contains(out, `["one","two three"]`) || !strings.Contains(out, "was split") {
		t.Fatalf("auto split failed:\n%s", out)
	}
	out, isErr = run(t, m, runInput{Command: helperExe + " args x | findstr x"})
	if !isErr || !strings.Contains(out, "shell syntax") {
		t.Fatalf("pipe without shell must be refused:\n%s", out)
	}
}

func TestAllowlistAndNotFound(t *testing.T) {
	m, _ := newExecMod(t, func(c *config.ExecConfig) { c.Allow = []string{"git"} })
	out, isErr := run(t, m, runInput{Command: helperExe, Args: []string{"args"}})
	if !isErr || !strings.Contains(out, "not in the exec.allow list") {
		t.Fatalf("expected allowlist refusal:\n%s", out)
	}
	m, _ = newExecMod(t, nil)
	out, isErr = run(t, m, runInput{Command: "gti", Args: []string{"status"}})
	if !isErr || !strings.Contains(out, "not found") || !strings.Contains(out, "git") {
		t.Fatalf("expected not-found with suggestion:\n%s", out)
	}
	m, _ = newExecMod(t, func(c *config.ExecConfig) { c.Allow = []string{"*"} })
	if out, isErr := run(t, m, runInput{Command: "format", Args: []string{"z:"}}); !isErr {
		t.Fatalf("format must be denied even with *:\n%s", out)
	}
}

func TestOutputDecodingAndCleanup(t *testing.T) {
	m, _ := newExecMod(t, nil)
	out, _ := run(t, m, runInput{Command: helperExe, Args: []string{"gbk"}})
	if !strings.Contains(out, "中文输出") {
		t.Fatalf("GBK output not decoded:\n%s", out)
	}
	out, _ = run(t, m, runInput{Command: helperExe, Args: []string{"ansi"}})
	if strings.Contains(out, "\x1b") || !strings.Contains(out, "red text") || strings.Contains(out, "progress 10%") || !strings.Contains(out, "progress 100%") {
		t.Fatalf("ANSI/progress cleanup failed:\n%q", out)
	}
	out, _ = run(t, m, runInput{Command: helperExe, Args: []string{"lines", "20000"}})
	if !strings.Contains(out, "line 1\n") || !strings.Contains(out, "line 20000") || !strings.Contains(out, "omitted") {
		t.Fatalf("head/tail truncation failed:\n%s", out[:min(len(out), 500)])
	}
	if len(out) > 30000 {
		t.Fatalf("output too large: %d bytes", len(out))
	}
	out, _ = run(t, m, runInput{Command: helperExe, Args: []string{"exit", "3"}})
	if !strings.Contains(out, "exit 3") || !strings.Contains(out, "something failed") {
		t.Fatalf("exit code/stderr missing:\n%s", out)
	}
}

func TestStdinClosedAndProvided(t *testing.T) {
	m, _ := newExecMod(t, nil)
	start := time.Now()
	out, _ := run(t, m, runInput{Command: helperExe, Args: []string{"stdin"}, TimeoutSeconds: 10})
	if !strings.Contains(out, `stdin=""`) || time.Since(start) > 5*time.Second {
		t.Fatalf("stdin should be closed (EOF) by default:\n%s", out)
	}
	out, _ = run(t, m, runInput{Command: helperExe, Args: []string{"stdin"}, Stdin: "yes\n"})
	if !strings.Contains(out, `stdin="yes\n"`) {
		t.Fatalf("stdin not delivered:\n%s", out)
	}
}

func TestTimeoutKillsProcessTree(t *testing.T) {
	m, root := newExecMod(t, nil)
	pidFile := filepath.Join(root, "child.pid")
	start := time.Now()
	out, _ := run(t, m, runInput{Command: helperExe, Args: []string{"sleep", "30", pidFile}, TimeoutSeconds: 2})
	if !strings.Contains(out, "TIMED OUT") || time.Since(start) > 10*time.Second {
		t.Fatalf("expected timeout:\n%s", out)
	}
	if !strings.Contains(out, "proc_start") {
		t.Fatalf("timeout should suggest proc_start:\n%s", out)
	}
	assertDead(t, pidFile)
}

func TestLeftoverChildrenAreStopped(t *testing.T) {
	m, root := newExecMod(t, nil)
	pidFile := filepath.Join(root, "orphan.pid")
	out, _ := run(t, m, runInput{Command: helperExe, Args: []string{"orphan", pidFile}, TimeoutSeconds: 20})
	if !strings.Contains(out, "parent done") || !strings.Contains(out, "background process") {
		t.Fatalf("expected leftover note:\n%s", out)
	}
	assertDead(t, pidFile)
}

func assertDead(t *testing.T, pidFile string) {
	t.Helper()
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("child pid file missing: %v", err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	deadline := time.Now().Add(5 * time.Second)
	for processAlive(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("child process %d is still alive", pid)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestBatchFileArgs(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows only")
	}
	m, root := newExecMod(t, func(c *config.ExecConfig) { c.Allow = append(c.Allow, "echo2") })
	bat := filepath.Join(root, "echo2.cmd")
	if err := os.WriteFile(bat, []byte("@echo [%~1] [%~2]\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, isErr := run(t, m, runInput{Command: bat, Args: []string{"a b", "c"}})
	if isErr || !strings.Contains(out, "[a b] [c]") {
		t.Fatalf("batch args:\n%s", out)
	}
}

func TestShellMode(t *testing.T) {
	m, _ := newExecMod(t, nil)
	out, isErr := run(t, m, runInput{Command: "echo hi", Shell: "cmd"})
	if !isErr || !strings.Contains(out, "allow_shell") {
		t.Fatalf("shell must be disabled by default:\n%s", out)
	}
	m, _ = newExecMod(t, func(c *config.ExecConfig) { c.AllowShell = true })
	if runtime.GOOS == "windows" {
		out, isErr = run(t, m, runInput{Command: `echo "a b" & echo 中文`, Shell: "cmd"})
		if isErr || !strings.Contains(out, `"a b"`) || !strings.Contains(out, "中文") {
			t.Fatalf("cmd shell:\n%s", out)
		}
		if _, err := exec.LookPath("pwsh"); err == nil {
			out, isErr = run(t, m, runInput{Command: `"x'y" + '中文' | ForEach-Object { $_.ToUpper() }`, Shell: "pwsh"})
			if isErr || !strings.Contains(out, "X'Y中文") {
				t.Fatalf("pwsh shell:\n%s", out)
			}
		}
	}
	out, isErr = run(t, m, runInput{Command: `Remove-Item -Recurse -Force C:\`, Shell: "pwsh"})
	if !isErr || !strings.Contains(out, "destructive") {
		t.Fatalf("destructive script must be refused:\n%s", out)
	}
}

func TestCwdConfinedToRoots(t *testing.T) {
	m, _ := newExecMod(t, nil)
	out, isErr := run(t, m, runInput{Command: helperExe, Args: []string{"args"}, Cwd: os.TempDir()})
	if !isErr || !strings.Contains(out, "invalid cwd") {
		t.Fatalf("cwd outside roots must be refused:\n%s", out)
	}
}
