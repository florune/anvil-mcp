package execops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/procjob"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type runInput struct {
	Command        string            `json:"command" jsonschema:"Program to run: git, npm, go, dotnet, python... A whole command line such as \"npm run build\" is accepted when args is empty. With shell set, this is the script text"`
	Args           []string          `json:"args,omitempty" jsonschema:"Arguments, one per item, passed verbatim: no quoting or escaping needed (spaces, quotes, $ and Chinese are safe)"`
	Cwd            string            `json:"cwd,omitempty" jsonschema:"Working directory (default: the workspace root)"`
	Env            map[string]string `json:"env,omitempty" jsonschema:"Extra environment variables for this command"`
	Stdin          string            `json:"stdin,omitempty" jsonschema:"Text fed to standard input (default: none, so interactive prompts end immediately instead of hanging)"`
	TimeoutSeconds int               `json:"timeout_seconds,omitempty" jsonschema:"Kill the whole process tree after this many seconds (default 60, max 600). For servers/watchers use proc_start"`
	Shell          string            `json:"shell,omitempty" jsonschema:"Only if pipes/redirection are truly needed: pwsh, powershell or cmd (requires exec.allow_shell). Command is then a script"`
}

func (m *Module) registerRunCommand(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "run_command",
		Description: "Use instead of typing commands into PowerShell/cmd. Runs a program with arguments passed as an array - no shell, so no quoting, " +
			"escaping, $variable or && problems. Output is decoded to UTF-8 (GBK console output is fixed), colors are stripped and long output keeps the start and the end. " +
			"On timeout the whole process tree is killed; stdin is closed so prompts cannot hang. Returns exit code, duration, stdout and stderr. " +
			"Example: {command: \"git\", args: [\"commit\", \"-m\", \"fix: 修复登录\"]} or {command: \"npm run build\", cwd: \"web\"}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Run Command",
			ReadOnlyHint:    false,
			DestructiveHint: boolPtr(true),
			IdempotentHint:  false,
			OpenWorldHint:   boolPtr(true),
		},
	}, m.handleRun)
}

func boolPtr(v bool) *bool { return &v }

func (m *Module) handleRun(ctx context.Context, _ *mcp.CallToolRequest, in runInput) (*mcp.CallToolResult, any, error) {
	cwd, res := m.resolveCwd(in.Cwd)
	if res != nil {
		return res, nil, nil
	}
	rc, err, hints := m.resolve(in, cwd)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error(), hints...), nil, nil
	}
	timeout := m.timeout(in.TimeoutSeconds)

	budget := m.cfg.MaxOutputBytes
	if budget <= 0 {
		budget = 24576
	}
	stdout := newHeadTail(budget/4, budget/2)
	stderr := newHeadTail(budget/8, budget/8)

	cmd := exec.Command(rc.exe, rc.args...)
	if rc.rawCmdLine != "" {
		setRawCmdLine(cmd, rc.rawCmdLine)
	}
	cmd.Dir = cwd
	cmd.Env = buildEnv(in.Env)
	if in.Stdin != "" {
		cmd.Stdin = strings.NewReader(in.Stdin)
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = 2 * time.Second
	procjob.Prepare(cmd)

	job, err := procjob.New()
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}
	defer job.Close()

	started := time.Now()
	if err := cmd.Start(); err != nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("start %s: %v", rc.display, err)), nil, nil
	}
	_ = job.Assign(cmd.Process)

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timedOut, canceled := false, false
	select {
	case err = <-done:
	case <-time.After(timeout):
		timedOut = true
		_ = job.Kill()
		err = <-done
	case <-ctx.Done():
		canceled = true
		_ = job.Kill()
		err = <-done
	}
	elapsed := time.Since(started)
	leftover := job.Leftover(300 * time.Millisecond)

	var b strings.Builder
	fmt.Fprintf(&b, "$ %s\n", rc.display)
	if rc.parsedFrom != "" {
		fmt.Fprintf(&b, "(command line was split into program + args; pass args as an array to control this)\n")
	}
	status := "exit 0"
	switch {
	case timedOut:
		status = fmt.Sprintf("TIMED OUT after %s; the process tree was killed", timeout)
	case canceled:
		status = "canceled; the process tree was killed"
	case cmd.ProcessState != nil:
		status = fmt.Sprintf("exit %d", cmd.ProcessState.ExitCode())
	case err != nil:
		status = "error: " + err.Error()
	}
	fmt.Fprintf(&b, "cwd %s | %s | %.2fs\n", cwd, status, elapsed.Seconds())
	if s := renderStream("stdout", stdout); s != "" {
		b.WriteString(s)
	}
	if s := renderStream("stderr", stderr); s != "" {
		b.WriteString(s)
	}
	if _, _, total, _ := stdout.snapshot(); total == 0 {
		if _, _, etotal, _ := stderr.snapshot(); etotal == 0 {
			b.WriteString("(no output)\n")
		}
	}

	var notes []string
	if timedOut {
		notes = append(notes, "for dev servers, watchers or anything that keeps running, use proc_start and read its output with proc_logs")
	}
	if leftover > 0 && !timedOut {
		notes = append(notes, fmt.Sprintf("%d background process(es) started by the command were still running and have been stopped; use proc_start for long-running processes", leftover))
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		notes = append(notes, "the program exited but a child kept its output open; output may be incomplete")
	}
	if code := exitCode(cmd); code == 9009 || strings.Contains(stderrText(stderr), "is not recognized as an internal or external command") {
		notes = append(notes, "a program invoked by this command was not found on PATH")
	}
	for _, n := range notes {
		fmt.Fprintf(&b, "[note] %s\n", n)
	}
	return mcpkit.Text(b.String(), m.maxOutputBytes()), nil, nil
}

func exitCode(cmd *exec.Cmd) int {
	if cmd.ProcessState == nil {
		return -1
	}
	return cmd.ProcessState.ExitCode()
}

func stderrText(h *headTail) string {
	head, tail, _, _ := h.snapshot()
	return decodeOutput(append(head, tail...))
}

func (m *Module) timeout(sec int) time.Duration {
	def := m.cfg.DefaultTimeoutSeconds
	if def <= 0 {
		def = 60
	}
	maxSec := m.cfg.MaxTimeoutSeconds
	if maxSec <= 0 {
		maxSec = 600
	}
	if sec <= 0 {
		sec = def
	}
	return time.Duration(min(sec, maxSec)) * time.Second
}

func (m *Module) resolveCwd(dir string) (string, *mcp.CallToolResult) {
	if strings.TrimSpace(dir) == "" {
		dir = m.guard.Base()
	}
	resolved, err := m.guard.ResolveExisting(dir)
	if err != nil {
		return "", mcpkit.ErrorWithHints("invalid cwd: " + err.Error())
	}
	if st, err := os.Stat(resolved); err != nil || !st.IsDir() {
		return "", mcpkit.ErrorWithHints(fmt.Sprintf("cwd %s is not a directory", resolved))
	}
	return resolved, nil
}

// buildEnv inherits the server environment, disables colors/pagers/prompts and
// applies overrides (case-insensitively on Windows).
func buildEnv(extra map[string]string) []string {
	defaults := map[string]string{
		"NO_COLOR": "1", "FORCE_COLOR": "0", "CLICOLOR": "0", "TERM": "dumb",
		"GIT_TERMINAL_PROMPT": "0", "GIT_PAGER": "cat", "PAGER": "cat",
		"PYTHONIOENCODING": "utf-8", "PYTHONUTF8": "1", "DOTNET_CLI_TELEMETRY_OPTOUT": "1",
	}
	env := os.Environ()
	set := func(k, v string) {
		prefix := strings.ToUpper(k) + "="
		for i, kv := range env {
			if strings.HasPrefix(strings.ToUpper(kv), prefix) {
				env[i] = k + "=" + v
				return
			}
		}
		env = append(env, k+"="+v)
	}
	for k, v := range defaults {
		set(k, v)
	}
	for k, v := range extra {
		if strings.TrimSpace(k) != "" {
			set(k, v)
		}
	}
	return env
}
