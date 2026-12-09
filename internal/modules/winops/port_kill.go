package winops

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/procjob"
	"github.com/florune/anvil-mcp/internal/textenc"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// protectedProcesses are never killed by port_kill.
var protectedProcesses = map[string]bool{
	"system": true, "idle": true, "svchost.exe": true, "lsass.exe": true, "services.exe": true,
	"wininit.exe": true, "winlogon.exe": true, "csrss.exe": true, "smss.exe": true,
	"explorer.exe": true, "dwm.exe": true, "spoolsv.exe": true, "registry": true, "memory compression": true,
}

type portKillInput struct {
	Port     int    `json:"port" jsonschema:"Local port whose owning process (and its child processes) should be stopped"`
	Protocol string `json:"protocol,omitempty" jsonschema:"tcp (default), udp or all"`
}

type killedProc struct {
	PID         int    `json:"pid"`
	ProcessName string `json:"process_name,omitempty"`
	CommandLine string `json:"command_line,omitempty"`
	Result      string `json:"result"`
}

type portKillOutput struct {
	Port      int          `json:"port"`
	Processes []killedProc `json:"processes"`
	PortFree  bool         `json:"port_free"`
	Hints     []string     `json:"hints,omitempty"`
}

func (m *Module) registerPortKill(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "port_kill",
		Description: "Use instead of netstat + taskkill/Stop-Process when a port is already in use (\"address already in use\", EADDRINUSE). " +
			"Finds the process listening on the port and stops it together with its child processes, then confirms the port is free. " +
			"System processes (System, svchost, lsass, ...) are never touched. Run port_inspect first if you need to see what owns the port. Example: {port: 8080}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Free a Port",
			ReadOnlyHint:    false,
			DestructiveHint: mcpkit.BoolPtr(true),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handlePortKill)
}

func (m *Module) handlePortKill(ctx context.Context, _ *mcp.CallToolRequest, in portKillInput) (*mcp.CallToolResult, any, error) {
	if runtime.GOOS != "windows" {
		return mcpkit.ErrorWithHints("port_kill is only supported on Windows"), nil, nil
	}
	if in.Port <= 0 || in.Port > 65535 {
		return mcpkit.ErrorWithHints(fmt.Sprintf("invalid port %d", in.Port), "port must be between 1 and 65535"), nil, nil
	}
	proto := strings.ToLower(strings.TrimSpace(in.Protocol))
	if proto == "" {
		proto = "tcp"
	}
	info, err := inspectPorts(ctx, in.Port, proto, maxPortLimitCap)
	if err != nil {
		return mcpkit.ErrorWithHints(fmt.Sprintf("inspect port %d: %v", in.Port, err)), nil, nil
	}

	out := portKillOutput{Port: in.Port}
	seen := map[int]bool{}
	for _, e := range info.Entries {
		if e.PID <= 0 || seen[e.PID] {
			continue
		}
		if proto == "tcp" && e.State != "" && !strings.EqualFold(e.State, "LISTENING") {
			continue // only the owner of the listening socket, not clients connected to it
		}
		seen[e.PID] = true
		kp := killedProc{PID: e.PID, ProcessName: e.ProcessName, CommandLine: e.CommandLine}
		switch {
		case e.PID == os.Getpid():
			kp.Result = "skipped: this is the anvil-mcp server itself"
		case e.PID <= 4 || protectedProcesses[strings.ToLower(e.ProcessName)]:
			kp.Result = "skipped: protected system process"
		default:
			kp.Result = killTree(ctx, e.PID)
		}
		out.Processes = append(out.Processes, kp)
	}
	if len(out.Processes) == 0 {
		out.PortFree = true
		out.Hints = append(out.Hints, fmt.Sprintf("nothing is listening on %s port %d", proto, in.Port))
		return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		after, err := inspectPorts(ctx, in.Port, proto, maxPortLimitCap)
		listening := false
		if err == nil {
			for _, e := range after.Entries {
				if proto != "tcp" || e.State == "" || strings.EqualFold(e.State, "LISTENING") {
					listening = true
				}
			}
		}
		if !listening || time.Now().After(deadline) {
			out.PortFree = !listening
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !out.PortFree {
		out.Hints = append(out.Hints, "the port is still in use; the owner may be a protected/elevated process or a service that restarts itself")
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

// killTree stops pid and its descendants with taskkill (arguments passed
// directly, no shell).
func killTree(ctx context.Context, pid int) string {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
	procjob.Prepare(cmd)
	outBytes, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(decodeConsole(outBytes))
		if msg == "" {
			msg = err.Error()
		}
		return "failed: " + firstLine(msg)
	}
	return "stopped (with child processes)"
}

func firstLine(s string) string {
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		return s[:i]
	}
	return s
}

// decodeConsole decodes console output that may be GBK (Chinese Windows) or UTF-8.
func decodeConsole(b []byte) string {
	if text, _, err := textenc.Decode(b); err == nil {
		return text
	}
	return string(b)
}
