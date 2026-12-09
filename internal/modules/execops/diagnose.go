package execops

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/procjob"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type diagnoseInput struct {
	Preset         string   `json:"preset,omitempty" jsonschema:"auto (default), go, go-test, tsc, eslint, dotnet, cargo, mvn, gradle, pytest. auto picks from go.mod, tsconfig.json, *.sln/*.csproj, Cargo.toml, pom.xml, build.gradle, pytest config"`
	Command        string   `json:"command,omitempty" jsonschema:"Run this program instead of a preset (same rules as run_command)"`
	Args           []string `json:"args,omitempty" jsonschema:"Arguments for command"`
	Cwd            string   `json:"cwd,omitempty" jsonschema:"Project directory (default: the workspace root)"`
	Output         string   `json:"output,omitempty" jsonschema:"Parse this already-captured build/test output instead of running anything"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty" jsonschema:"Default 300, max 600"`
	MaxDiagnostics int      `json:"max_diagnostics,omitempty" jsonschema:"Default 100, max 500; errors are listed before warnings"`
}

type diagnoseOutput struct {
	Command     string       `json:"command,omitempty"`
	Cwd         string       `json:"cwd,omitempty"`
	ExitCode    *int         `json:"exit_code,omitempty"`
	TimedOut    bool         `json:"timed_out,omitempty"`
	DurationSec float64      `json:"duration_sec,omitempty"`
	Errors      int          `json:"errors"`
	Warnings    int          `json:"warnings"`
	Truncated   bool         `json:"truncated,omitempty"`
	Diagnostics []diagnostic `json:"diagnostics"`
	OutputTail  string       `json:"output_tail,omitempty" jsonschema:"Last lines of raw output, included when nothing could be parsed or the command failed without diagnostics"`
	Hints       []string     `json:"hints,omitempty"`
}

func (m *Module) registerDiagnose(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "build_diagnose",
		Description: "Use instead of reading hundreds of lines of build output. Runs the project's build/type-check/test command (auto-detected, a preset, " +
			"or your own) and returns only the problems as {file, line, col, severity, code, message}, errors first and de-duplicated. " +
			"Understands go build/vet/test, tsc, eslint, dotnet/msbuild, cargo/rustc, javac/maven, pytest/Python tracebacks and gcc/clang. " +
			"Can also parse output you already have (output). Example: {} in a Go/TS/.NET project, or {preset: \"go-test\", cwd: \"backend\"}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Build Diagnostics",
			ReadOnlyHint:    false,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  false,
			OpenWorldHint:   mcpkit.BoolPtr(true),
		},
	}, m.handleDiagnose)
}

func (m *Module) handleDiagnose(ctx context.Context, _ *mcp.CallToolRequest, in diagnoseInput) (*mcp.CallToolResult, any, error) {
	limit := in.MaxDiagnostics
	if limit <= 0 {
		limit = 100
	}
	limit = min(limit, 500)

	if strings.TrimSpace(in.Output) != "" {
		cwd := ""
		if in.Cwd != "" {
			cwd, _ = m.resolveCwd(in.Cwd)
		}
		out := summarize(parseDiagnostics(in.Output, cwd), limit)
		if len(out.Diagnostics) == 0 {
			out.OutputTail = tailLines(in.Output, 40)
			out.Hints = append(out.Hints, "no known diagnostic format was recognized; the tail of the output is included")
		}
		return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
	}

	cwd, res := m.resolveCwd(in.Cwd)
	if res != nil {
		return res, nil, nil
	}
	cmdIn := runInput{Command: in.Command, Args: in.Args}
	if strings.TrimSpace(in.Command) == "" {
		preset := strings.ToLower(strings.TrimSpace(in.Preset))
		if preset == "" || preset == "auto" {
			preset = detectPreset(cwd)
			if preset == "" {
				return mcpkit.ErrorWithHints("could not detect the project type in "+cwd,
					"pass preset (go, go-test, tsc, eslint, dotnet, cargo, mvn, gradle, pytest) or command/args", "or set cwd to the project directory"), nil, nil
			}
		}
		var ok bool
		cmdIn, ok = presetCommand(preset, cwd)
		if !ok {
			return mcpkit.ErrorWithHints(fmt.Sprintf("unknown preset %q", in.Preset), "use go, go-test, tsc, eslint, dotnet, cargo, mvn, gradle or pytest"), nil, nil
		}
	}
	rc, err, hints := m.resolve(cmdIn, cwd)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error(), hints...), nil, nil
	}
	timeoutSec := in.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 300
	}
	timeout := m.timeout(timeoutSec)

	text, exitCode, timedOut, elapsed, err := runCapture(ctx, rc, cwd, timeout)
	if err != nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("run %s: %v", rc.display, err)), nil, nil
	}
	out := summarize(parseDiagnostics(text, cwd), limit)
	out.Command, out.Cwd, out.TimedOut, out.DurationSec = rc.display, cwd, timedOut, float64(elapsed.Milliseconds())/1000
	if !timedOut {
		out.ExitCode = &exitCode
	}
	switch {
	case timedOut:
		out.Hints = append(out.Hints, fmt.Sprintf("the command timed out after %s; raise timeout_seconds or narrow the target", timeout))
		out.OutputTail = tailLines(text, 40)
	case exitCode != 0 && out.Errors == 0:
		out.OutputTail = tailLines(text, 40)
		out.Hints = append(out.Hints, "the command failed but no file/line diagnostics were recognized; see output_tail")
	case exitCode == 0 && out.Errors == 0 && out.Warnings == 0:
		out.Hints = append(out.Hints, "clean: no errors or warnings")
	}
	if strings.TrimSpace(in.Cwd) == "" && m.guard.BaseSource() == "first_root" {
		out.Hints = append(out.Hints, fmt.Sprintf("no project directory is known, so this ran in %s; pass cwd with your project directory", cwd))
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

func summarize(ds []diagnostic, limit int) diagnoseOutput {
	out := diagnoseOutput{Diagnostics: []diagnostic{}}
	for _, d := range ds {
		switch d.Severity {
		case "error":
			out.Errors++
		case "warning":
			out.Warnings++
		}
	}
	if len(ds) > limit {
		ds = ds[:limit]
		out.Truncated = true
	}
	out.Diagnostics = append(out.Diagnostics, ds...)
	return out
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(strings.ReplaceAll(s, "\r\n", "\n"), "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// detectPreset guesses the check command from project markers in dir.
func detectPreset(dir string) string {
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err == nil
	}
	glob := func(p string) bool {
		m, _ := filepath.Glob(filepath.Join(dir, p))
		return len(m) > 0
	}
	switch {
	case has("go.mod"):
		return "go"
	case has("tsconfig.json"):
		return "tsc"
	case glob("*.sln"), glob("*.csproj"):
		return "dotnet"
	case has("Cargo.toml"):
		return "cargo"
	case has("pom.xml"):
		return "mvn"
	case has("build.gradle"), has("build.gradle.kts"):
		return "gradle"
	case has("pytest.ini"), has("conftest.py"), has("pyproject.toml") && has("tests"):
		return "pytest"
	case has("package.json") && (has(".eslintrc.js") || has(".eslintrc.json") || has(".eslintrc.cjs") || has("eslint.config.js") || has("eslint.config.mjs")):
		return "eslint"
	}
	return ""
}

// presetCommand returns the command for a preset, preferring project-local tools.
func presetCommand(preset, dir string) (runInput, bool) {
	local := func(tool string) string {
		for _, ext := range []string{".cmd", ".exe", ""} {
			p := filepath.Join(dir, "node_modules", ".bin", tool+ext)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
		return ""
	}
	gradle := "gradle"
	if _, err := os.Stat(filepath.Join(dir, "gradlew.bat")); err == nil {
		gradle = filepath.Join(dir, "gradlew.bat")
	}
	switch preset {
	case "go":
		return runInput{Command: "go", Args: []string{"vet", "./..."}}, true
	case "go-test":
		return runInput{Command: "go", Args: []string{"test", "./..."}}, true
	case "tsc":
		if p := local("tsc"); p != "" {
			return runInput{Command: p, Args: []string{"--noEmit", "--pretty", "false"}}, true
		}
		return runInput{Command: "npx", Args: []string{"--no-install", "tsc", "--noEmit", "--pretty", "false"}}, true
	case "eslint":
		if p := local("eslint"); p != "" {
			return runInput{Command: p, Args: []string{"."}}, true
		}
		return runInput{Command: "npx", Args: []string{"--no-install", "eslint", "."}}, true
	case "dotnet":
		return runInput{Command: "dotnet", Args: []string{"build", "-nologo", "-v", "q", "-clp:NoSummary"}}, true
	case "cargo":
		return runInput{Command: "cargo", Args: []string{"check", "--quiet"}}, true
	case "mvn":
		return runInput{Command: "mvn", Args: []string{"-q", "-B", "test-compile"}}, true
	case "gradle":
		return runInput{Command: gradle, Args: []string{"build", "-q", "--console=plain", "-x", "test"}}, true
	case "pytest":
		return runInput{Command: "python", Args: []string{"-m", "pytest", "-q", "--tb=short", "--no-header", "-rf"}}, true
	}
	return runInput{}, false
}

// runCapture runs a resolved command to completion, capturing combined output
// (up to ~2 MB head + 256 KB tail) inside a job object.
func runCapture(ctx context.Context, rc *resolvedCommand, cwd string, timeout time.Duration) (string, int, bool, time.Duration, error) {
	buf := newHeadTail(2<<20, 256<<10)
	cmd := exec.Command(rc.exe, rc.args...)
	if rc.rawCmdLine != "" {
		setRawCmdLine(cmd, rc.rawCmdLine)
	}
	cmd.Dir = cwd
	cmd.Env = buildEnv(nil)
	cmd.Stdout = buf
	cmd.Stderr = buf
	cmd.WaitDelay = 2 * time.Second
	procjob.Prepare(cmd)
	job, err := procjob.New()
	if err != nil {
		return "", 0, false, 0, err
	}
	defer job.Close()
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return "", 0, false, 0, err
	}
	_ = job.Assign(cmd.Process)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timedOut := false
	select {
	case <-done:
	case <-time.After(timeout):
		timedOut = true
		_ = job.Kill()
		<-done
	case <-ctx.Done():
		_ = job.Kill()
		<-done
	}
	head, tail, _, dropped := buf.snapshot()
	text := decodeOutput(head)
	if dropped {
		text += "\n... [output truncated] ...\n"
	}
	text += decodeOutput(tail)
	code := -1
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	return text, code, timedOut, time.Since(start), nil
}
