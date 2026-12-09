package execops

import (
	"context"
	"fmt"
	"net"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/procjob"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxManagedProcs = 20
	maxLogLines     = 3000
	maxLogLineBytes = 4000
)

// ---------- line log ----------

type logLine struct {
	seq    int
	stderr bool
	text   string
}

// lineLog keeps the last maxLogLines decoded lines of a process's output.
type lineLog struct {
	mu      sync.Mutex
	lines   []logLine
	nextSeq int
	partial [2][]byte // per stream: bytes after the last newline
	notify  chan struct{}
}

func newLineLog() *lineLog { return &lineLog{nextSeq: 1, notify: make(chan struct{}, 1)} }

type streamWriter struct {
	l      *lineLog
	stderr bool
}

func (w streamWriter) Write(p []byte) (int, error) {
	w.l.write(p, w.stderr)
	return len(p), nil
}

func (l *lineLog) write(p []byte, stderr bool) {
	l.mu.Lock()
	idx := 0
	if stderr {
		idx = 1
	}
	buf := append(l.partial[idx], p...)
	for {
		i := strings.IndexByte(string(buf), '\n')
		if i < 0 {
			break
		}
		l.appendLine(buf[:i], stderr)
		buf = buf[i+1:]
	}
	if len(buf) > maxLogLineBytes { // a very long line without newline
		l.appendLine(buf, stderr)
		buf = nil
	}
	l.partial[idx] = append([]byte(nil), buf...)
	l.mu.Unlock()
	select {
	case l.notify <- struct{}{}:
	default:
	}
}

func (l *lineLog) appendLine(raw []byte, stderr bool) {
	text := strings.TrimRight(decodeOutput(raw), "\r\n")
	if len(text) > maxLogLineBytes {
		text = text[:maxLogLineBytes] + "…"
	}
	l.lines = append(l.lines, logLine{seq: l.nextSeq, stderr: stderr, text: text})
	l.nextSeq++
	if over := len(l.lines) - maxLogLines; over > 0 {
		l.lines = append(l.lines[:0:0], l.lines[over:]...)
	}
}

func (l *lineLog) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, b := range l.partial {
		if len(b) > 0 {
			l.appendLine(b, i == 1)
			l.partial[i] = nil
		}
	}
}

// query returns lines with seq >= since (or the last tail lines when since<=0),
// filtered by re, and the next cursor.
func (l *lineLog) query(since, tail int, re *regexp.Regexp, stream string) ([]logLine, int, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var sel []logLine
	for _, ln := range l.lines {
		if since > 0 && ln.seq < since {
			continue
		}
		if stream == "stdout" && ln.stderr || stream == "stderr" && !ln.stderr {
			continue
		}
		if re != nil && !re.MatchString(ln.text) {
			continue
		}
		sel = append(sel, ln)
	}
	dropped := 0
	if len(l.lines) > 0 && since > 0 && since < l.lines[0].seq {
		dropped = l.lines[0].seq - since
	}
	if tail > 0 && len(sel) > tail {
		sel = sel[len(sel)-tail:]
	}
	return sel, l.nextSeq, dropped
}

func (l *lineLog) matches(re *regexp.Regexp) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, ln := range l.lines {
		if re.MatchString(ln.text) {
			return true
		}
	}
	for _, b := range l.partial {
		if len(b) > 0 && re.MatchString(decodeOutput(b)) {
			return true
		}
	}
	return false
}

// ---------- process registry ----------

type managedProc struct {
	id      string
	display string
	cwd     string
	pid     int
	started time.Time
	cmd     *exec.Cmd
	job     *procjob.Job
	log     *lineLog
	done    chan struct{}

	mu       sync.Mutex
	exited   bool
	exitCode int
	ended    time.Time
	stopped  bool
}

func (p *managedProc) state() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case !p.exited:
		return fmt.Sprintf("running %s", time.Since(p.started).Round(time.Second))
	case p.stopped:
		return "stopped"
	default:
		return fmt.Sprintf("exited %d after %s", p.exitCode, p.ended.Sub(p.started).Round(100*time.Millisecond))
	}
}

func (p *managedProc) running() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.exited
}

type procRegistry struct {
	mu    sync.Mutex
	procs map[string]*managedProc
	seq   int
}

func (r *procRegistry) get(id string) *managedProc {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.procs[id]
}

func (r *procRegistry) list() []*managedProc {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*managedProc, 0, len(r.procs))
	for _, p := range r.procs {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].started.Before(out[j].started) })
	return out
}

func (r *procRegistry) ids() []string {
	var ids []string
	for _, p := range r.list() {
		ids = append(ids, p.id)
	}
	return ids
}

func (r *procRegistry) stopAll() {
	for _, p := range r.list() {
		stopProc(p)
	}
}

func stopProc(p *managedProc) {
	if p.running() {
		p.mu.Lock()
		p.stopped = true
		p.mu.Unlock()
		_ = p.job.Kill()
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
		}
	}
}

// ---------- tools ----------

type procStartInput struct {
	Command            string            `json:"command" jsonschema:"Program to start (same rules as run_command): npm, go, dotnet, python... A whole command line is accepted when args is empty"`
	Args               []string          `json:"args,omitempty" jsonschema:"Arguments, one per item, passed verbatim"`
	Cwd                string            `json:"cwd,omitempty" jsonschema:"Working directory (default: the workspace root)"`
	Env                map[string]string `json:"env,omitempty" jsonschema:"Extra environment variables"`
	Shell              string            `json:"shell,omitempty" jsonschema:"pwsh, powershell or cmd (requires exec.allow_shell)"`
	Name               string            `json:"name,omitempty" jsonschema:"Short id for this process (default: derived from the program name), used by proc_logs/proc_stop"`
	WaitForPort        int               `json:"wait_for_port,omitempty" jsonschema:"Return once something listens on this local TCP port (e.g. 5173, 8080)"`
	WaitForLog         string            `json:"wait_for_log,omitempty" jsonschema:"Return once an output line matches this regular expression (e.g. 'ready|listening|compiled')"`
	WaitTimeoutSeconds int               `json:"wait_timeout_seconds,omitempty" jsonschema:"How long to wait for readiness (default 30, max 300). The process keeps running after the wait ends"`
}

type procIDInput struct {
	ID string `json:"id" jsonschema:"Process id from proc_start / proc_status, or 'all' (proc_stop only)"`
}

type procLogsInput struct {
	ID     string `json:"id" jsonschema:"Process id from proc_start / proc_status"`
	Tail   int    `json:"tail,omitempty" jsonschema:"Return only the last N matching lines (default 60, max 500)"`
	Since  int    `json:"since,omitempty" jsonschema:"Return lines from this cursor on (use next_since from the previous call to read only new output)"`
	Grep   string `json:"grep,omitempty" jsonschema:"Only lines matching this regular expression (case-insensitive)"`
	Stream string `json:"stream,omitempty" jsonschema:"all (default), stdout or stderr"`
}

func (m *Module) registerProcTools(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "proc_start",
		Description: "Use instead of Start-Process or a run_command that never returns (npm run dev, go run ., dotnet watch, python -m http.server). " +
			"Starts a long-running program in the background, optionally waits until a port is listening or a log line matches, and returns its id plus the first output. " +
			"Read more output with proc_logs, stop it with proc_stop. Processes are killed when the MCP server exits. " +
			"Example: {command: \"npm\", args: [\"run\", \"dev\"], cwd: \"web\", wait_for_port: 5173}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Start Background Process",
			ReadOnlyHint:    false,
			DestructiveHint: mcpkit.BoolPtr(true),
			IdempotentHint:  false,
			OpenWorldHint:   mcpkit.BoolPtr(true),
		},
	}, m.handleProcStart)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "proc_status",
		Description: "List background processes started with proc_start: id, pid, running/exited state, exit code, uptime and command.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Background Process Status",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleProcStatus)
	mcp.AddTool(s, &mcp.Tool{
		Name: "proc_logs",
		Description: "Read output of a background process started with proc_start: last N lines, only new lines since a cursor, or lines matching a regex " +
			"(e.g. grep: 'error|warn'). Output is decoded to UTF-8 with colors stripped. Example: {id: \"web\", since: 120}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Background Process Logs",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleProcLogs)
	mcp.AddTool(s, &mcp.Tool{
		Name:        "proc_stop",
		Description: "Stop a background process started with proc_start, including every child process it spawned (id or 'all'). Returns the final state and last output lines.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Stop Background Process",
			ReadOnlyHint:    false,
			DestructiveHint: mcpkit.BoolPtr(true),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleProcStop)
}

func (m *Module) handleProcStart(ctx context.Context, _ *mcp.CallToolRequest, in procStartInput) (*mcp.CallToolResult, any, error) {
	cwd, res := m.resolveCwd(in.Cwd)
	if res != nil {
		return res, nil, nil
	}
	rc, err, hints := m.resolve(runInput{Command: in.Command, Args: in.Args, Shell: in.Shell}, cwd)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error(), hints...), nil, nil
	}
	var logRe *regexp.Regexp
	if in.WaitForLog != "" {
		if logRe, err = regexp.Compile("(?i)" + in.WaitForLog); err != nil {
			return mcpkit.ErrorWithHints(fmt.Sprintf("invalid wait_for_log regex: %v", err)), nil, nil
		}
	}

	m.procs.mu.Lock()
	running := 0
	for _, p := range m.procs.procs {
		if p.running() {
			running++
		}
	}
	if running >= maxManagedProcs {
		m.procs.mu.Unlock()
		return mcpkit.ErrorWithHints(fmt.Sprintf("too many background processes (%d running)", running), "stop some with proc_stop"), nil, nil
	}
	id := sanitizeID(in.Name)
	if id == "" {
		id = sanitizeID(programKey(rc.exe))
	}
	if existing, ok := m.procs.procs[id]; ok {
		if existing.running() {
			m.procs.mu.Unlock()
			return mcpkit.ErrorWithHints(fmt.Sprintf("a process with id %q is already running (pid %d)", id, existing.pid),
				fmt.Sprintf("stop it first with proc_stop {id: %q}, or pass a different name", id)), nil, nil
		}
		delete(m.procs.procs, id)
	}
	m.procs.mu.Unlock()

	log := newLineLog()
	cmd := exec.Command(rc.exe, rc.args...)
	if rc.rawCmdLine != "" {
		setRawCmdLine(cmd, rc.rawCmdLine)
	}
	cmd.Dir = cwd
	cmd.Env = buildEnv(in.Env)
	cmd.Stdout = streamWriter{log, false}
	cmd.Stderr = streamWriter{log, true}
	cmd.WaitDelay = 2 * time.Second
	procjob.Prepare(cmd)
	job, err := procjob.New()
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}
	if err := cmd.Start(); err != nil {
		job.Close()
		return mcpkit.ErrorWithHints(fmt.Sprintf("start %s: %v", rc.display, err)), nil, nil
	}
	_ = job.Assign(cmd.Process)

	p := &managedProc{id: id, display: rc.display, cwd: cwd, pid: cmd.Process.Pid, started: time.Now(), cmd: cmd, job: job, log: log, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		log.flush()
		p.mu.Lock()
		p.exited = true
		p.ended = time.Now()
		if cmd.ProcessState != nil {
			p.exitCode = cmd.ProcessState.ExitCode()
		}
		p.mu.Unlock()
		_ = job.Kill()
		_ = job.Close()
		close(p.done)
	}()
	m.procs.mu.Lock()
	m.procs.procs[id] = p
	m.procs.mu.Unlock()

	// Wait for readiness.
	waitSec := in.WaitTimeoutSeconds
	if waitSec <= 0 {
		waitSec = 30
	}
	waitSec = min(waitSec, 300)
	ready, reason := false, ""
	wantWait := in.WaitForPort > 0 || logRe != nil
	if !wantWait {
		// Give it a moment so early failures and the first lines are visible.
		select {
		case <-p.done:
		case <-time.After(1500 * time.Millisecond):
		case <-ctx.Done():
		}
	} else {
		deadline := time.After(time.Duration(waitSec) * time.Second)
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
	wait:
		for {
			if in.WaitForPort > 0 && portListening(in.WaitForPort) {
				ready, reason = true, fmt.Sprintf("port %d is listening", in.WaitForPort)
				break
			}
			if logRe != nil && log.matches(logRe) {
				ready, reason = true, fmt.Sprintf("output matched %q", in.WaitForLog)
				break
			}
			select {
			case <-p.done:
				break wait
			case <-deadline:
				reason = fmt.Sprintf("not ready after %ds (still running; check proc_logs)", waitSec)
				break wait
			case <-ctx.Done():
				reason = "wait canceled (process keeps running)"
				break wait
			case <-tick.C:
			case <-log.notify:
			}
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "id %s | pid %d | %s\n$ %s\ncwd %s\n", id, p.pid, p.state(), rc.display, cwd)
	if wantWait {
		if ready {
			fmt.Fprintf(&b, "ready: %s\n", reason)
		} else if !p.running() {
			b.WriteString("ready: NO - the process exited before becoming ready\n")
		} else {
			fmt.Fprintf(&b, "ready: NO - %s\n", reason)
		}
	}
	lines, next, _ := log.query(0, 40, nil, "all")
	writeLogLines(&b, lines)
	fmt.Fprintf(&b, "[next_since=%d] use proc_logs {id: %q, since: %d} for new output; proc_stop {id: %q} to stop\n", next, id, next, id)
	if !p.running() {
		b.WriteString("[note] the process has already exited; see the output above for the reason\n")
	}
	return mcpkit.Text(b.String(), m.maxOutputBytes()), nil, nil
}

func writeLogLines(b *strings.Builder, lines []logLine) {
	if len(lines) == 0 {
		b.WriteString("(no output yet)\n")
		return
	}
	b.WriteString("--- output ---\n")
	for _, l := range lines {
		if l.stderr {
			b.WriteString("[err] ")
		}
		b.WriteString(l.text)
		b.WriteByte('\n')
	}
}

func (m *Module) handleProcStatus(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, any, error) {
	procs := m.procs.list()
	if len(procs) == 0 {
		return mcpkit.Text("no background processes (start one with proc_start)", m.maxOutputBytes()), nil, nil
	}
	var b strings.Builder
	for _, p := range procs {
		_, next, _ := p.log.query(0, 1, nil, "all")
		fmt.Fprintf(&b, "%s | pid %d | %s | %d output lines | $ %s | cwd %s\n", p.id, p.pid, p.state(), next-1, p.display, p.cwd)
	}
	return mcpkit.Text(b.String(), m.maxOutputBytes()), nil, nil
}

func (m *Module) handleProcLogs(_ context.Context, _ *mcp.CallToolRequest, in procLogsInput) (*mcp.CallToolResult, any, error) {
	p := m.procs.get(strings.TrimSpace(in.ID))
	if p == nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("no background process with id %q", in.ID), knownIDsHint(m.procs.ids())), nil, nil
	}
	var re *regexp.Regexp
	if in.Grep != "" {
		var err error
		if re, err = regexp.Compile("(?i)" + in.Grep); err != nil {
			return mcpkit.ErrorWithHints(fmt.Sprintf("invalid grep regex: %v", err)), nil, nil
		}
	}
	tail := in.Tail
	if tail <= 0 {
		tail = 60
	}
	tail = min(tail, 500)
	stream := strings.ToLower(strings.TrimSpace(in.Stream))
	lines, next, dropped := p.log.query(in.Since, tail, re, stream)
	var b strings.Builder
	fmt.Fprintf(&b, "id %s | pid %d | %s\n", p.id, p.pid, p.state())
	if dropped > 0 {
		fmt.Fprintf(&b, "[note] %d older lines were discarded (only the last %d are kept)\n", dropped, maxLogLines)
	}
	writeLogLines(&b, lines)
	fmt.Fprintf(&b, "[next_since=%d]\n", next)
	return mcpkit.Text(b.String(), m.maxOutputBytes()), nil, nil
}

func (m *Module) handleProcStop(_ context.Context, _ *mcp.CallToolRequest, in procIDInput) (*mcp.CallToolResult, any, error) {
	id := strings.TrimSpace(in.ID)
	var targets []*managedProc
	if strings.EqualFold(id, "all") {
		targets = m.procs.list()
	} else if p := m.procs.get(id); p != nil {
		targets = []*managedProc{p}
	} else {
		return mcpkit.ErrorWithHints(fmt.Sprintf("no background process with id %q", id), knownIDsHint(m.procs.ids())), nil, nil
	}
	var b strings.Builder
	for _, p := range targets {
		stopProc(p)
		fmt.Fprintf(&b, "id %s | pid %d | %s\n", p.id, p.pid, p.state())
		lines, _, _ := p.log.query(0, 15, nil, "all")
		writeLogLines(&b, lines)
	}
	if len(targets) == 0 {
		b.WriteString("no background processes\n")
	}
	return mcpkit.Text(b.String(), m.maxOutputBytes()), nil, nil
}

func knownIDsHint(ids []string) string {
	if len(ids) == 0 {
		return "no background processes exist; start one with proc_start"
	}
	return "known ids: " + strings.Join(ids, ", ")
}

var idSanitizer = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

func sanitizeID(s string) string {
	s = strings.Trim(idSanitizer.ReplaceAllString(strings.TrimSpace(s), "-"), "-")
	if len(s) > 40 {
		s = s[:40]
	}
	return strings.ToLower(s)
}

func portListening(port int) bool {
	for _, host := range []string{"127.0.0.1", "::1"} {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 200*time.Millisecond)
		if err == nil {
			c.Close()
			return true
		}
	}
	return false
}
