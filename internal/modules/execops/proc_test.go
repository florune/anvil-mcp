package execops

import (
	"context"
	"net"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func txt(res *mcp.CallToolResult) string { return res.Content[0].(*mcp.TextContent).Text }

func TestProcLifecycle(t *testing.T) {
	m, _ := newExecMod(t, nil)
	defer m.Close()
	ctx := context.Background()
	port := freePort(t)

	res, _, _ := m.handleProcStart(ctx, nil, procStartInput{Command: helperExe, Args: []string{"serve", strconv.Itoa(port)}, Name: "api", WaitForPort: port, WaitTimeoutSeconds: 15})
	out := txt(res)
	if res.IsError || !strings.Contains(out, "id api") || !strings.Contains(out, "ready: port") || !strings.Contains(out, "server ready") {
		t.Fatalf("proc_start:\n%s", out)
	}
	if !portListening(port) {
		t.Fatal("port should be listening")
	}

	// Duplicate id is refused while running.
	res, _, _ = m.handleProcStart(ctx, nil, procStartInput{Command: helperExe, Args: []string{"serve", "1"}, Name: "api"})
	if !res.IsError || !strings.Contains(txt(res), "already running") {
		t.Fatalf("duplicate id:\n%s", txt(res))
	}

	res, _, _ = m.handleProcStatus(ctx, nil, struct{}{})
	if !strings.Contains(txt(res), "api | pid") || !strings.Contains(txt(res), "running") {
		t.Fatalf("proc_status:\n%s", txt(res))
	}

	// Incremental reads with the cursor.
	time.Sleep(400 * time.Millisecond)
	res, _, _ = m.handleProcLogs(ctx, nil, procLogsInput{ID: "api", Tail: 5})
	first := txt(res)
	next := regexp.MustCompile(`next_since=(\d+)`).FindStringSubmatch(first)
	if next == nil || !strings.Contains(first, "tick") {
		t.Fatalf("proc_logs:\n%s", first)
	}
	since, _ := strconv.Atoi(next[1])
	time.Sleep(400 * time.Millisecond)
	res, _, _ = m.handleProcLogs(ctx, nil, procLogsInput{ID: "api", Since: since})
	if strings.Contains(txt(res), "server ready") || !strings.Contains(txt(res), "tick") {
		t.Fatalf("since cursor should return only new lines:\n%s", txt(res))
	}
	res, _, _ = m.handleProcLogs(ctx, nil, procLogsInput{ID: "api", Grep: "READY"})
	if !strings.Contains(txt(res), "server ready") || strings.Contains(txt(res), "tick") {
		t.Fatalf("grep:\n%s", txt(res))
	}
	res, _, _ = m.handleProcLogs(ctx, nil, procLogsInput{ID: "nope"})
	if !res.IsError || !strings.Contains(txt(res), "known ids: api") {
		t.Fatalf("unknown id hint:\n%s", txt(res))
	}

	res, _, _ = m.handleProcStop(ctx, nil, procIDInput{ID: "api"})
	if !strings.Contains(txt(res), "stopped") {
		t.Fatalf("proc_stop:\n%s", txt(res))
	}
	deadline := time.Now().Add(5 * time.Second)
	for portListening(port) {
		if time.Now().After(deadline) {
			t.Fatal("port still listening after proc_stop")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestProcWaitForLogAndEarlyExit(t *testing.T) {
	m, _ := newExecMod(t, nil)
	defer m.Close()
	ctx := context.Background()
	port := freePort(t)
	res, _, _ := m.handleProcStart(ctx, nil, procStartInput{Command: helperExe, Args: []string{"serve", strconv.Itoa(port)}, WaitForLog: "server ready", WaitTimeoutSeconds: 15})
	if !strings.Contains(txt(res), "ready: output matched") || !strings.Contains(txt(res), "id helper") {
		t.Fatalf("wait_for_log:\n%s", txt(res))
	}

	res, _, _ = m.handleProcStart(ctx, nil, procStartInput{Command: helperExe, Args: []string{"exit", "3"}, Name: "bad", WaitForPort: freePort(t), WaitTimeoutSeconds: 10})
	out := txt(res)
	if !strings.Contains(out, "exited before becoming ready") || !strings.Contains(out, "something failed") || !strings.Contains(out, "exited 3") {
		t.Fatalf("early exit:\n%s", out)
	}

	// Close stops everything that is still running.
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for portListening(port) {
		if time.Now().After(deadline) {
			t.Fatal("Module.Close did not stop background processes")
		}
		time.Sleep(100 * time.Millisecond)
	}
}
