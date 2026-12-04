package winops

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newTestModule(t *testing.T, root string) *Module {
	t.Helper()
	guard, err := security.NewGuard([]string{root})
	if err != nil {
		t.Fatalf("NewGuard failed: %v", err)
	}
	cfg := config.Default()
	return New(cfg.WinOps, cfg.Security, guard)
}

func resultText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil {
		t.Fatal("nil CallToolResult")
	}
	if len(res.Content) != 1 {
		t.Fatalf("len(Content) = %d, want 1", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("Content[0] = %T, want *mcp.TextContent", res.Content[0])
	}
	return tc.Text
}

func decodeResult[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", resultText(t, res))
	}
	var out T
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatalf("unmarshal result JSON failed: %v\nraw:\n%s", err, resultText(t, res))
	}
	return out
}

func TestModuleRegisterMCPTools(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root)
	if mod.Name() != "winops" {
		t.Fatalf("Name() = %q, want winops", mod.Name())
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0.0.1"}, nil)
	if err := mod.Register(srv); err != nil {
		t.Fatalf("Register failed: %v", err)
	}

	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()

	cli := mcp.NewClient(&mcp.Implementation{Name: "cli", Version: "0.0.1"}, nil)
	cs, err := cli.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	list, err := cs.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, tool := range list.Tools {
		got[tool.Name] = true
	}
	for _, want := range []string{"port_inspect", "clipboard_tool"} {
		if !got[want] {
			t.Errorf("expected tool %q to be registered", want)
		}
	}
	if err := mod.Close(); err != nil {
		t.Errorf("Close failed: %v", err)
	}
}

func TestParseNetstatOutput(t *testing.T) {
	sample := `
Active Connections

  Proto  Local Address          Foreign Address        State           PID
  TCP    0.0.0.0:135            0.0.0.0:0              LISTENING       1776
  TCP    127.0.0.1:8080         0.0.0.0:0              LISTENING       4242
  TCP    127.0.0.1:8080         127.0.0.1:51234        ESTABLISHED     4242
  TCP    [::1]:8080             [::]:0                 LISTENING       4242
  UDP    0.0.0.0:5353           *:*                                    9999
`
	// Default tcp listening filter.
	tcpListen := parseNetstatOutput(sample, 0, "tcp")
	if len(tcpListen) != 3 {
		t.Fatalf("expected 3 TCP LISTENING entries, got %+v", tcpListen)
	}

	// Specific port filter (includes LISTENING and ESTABLISHED on local port 8080).
	port8080 := parseNetstatOutput(sample, 8080, "tcp")
	if len(port8080) != 3 {
		t.Fatalf("expected 3 TCP entries on port 8080, got %+v", port8080)
	}

	// UDP filter.
	udpEntries := parseNetstatOutput(sample, 0, "udp")
	if len(udpEntries) != 1 || udpEntries[0].Port != 5353 || udpEntries[0].PID != 9999 {
		t.Errorf("unexpected UDP entries: %+v", udpEntries)
	}
}

func TestPortInspectLiveListener(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("live Windows port_inspect test runs on Windows")
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen failed: %v", err)
	}
	defer ln.Close()

	tcpAddr := ln.Addr().(*net.TCPAddr)
	myPID := os.Getpid()

	mod := newTestModule(t, t.TempDir())
	res, _, _ := mod.handlePortInspect(context.Background(), nil, portInspectInput{
		Port:     tcpAddr.Port,
		Protocol: "tcp",
	})
	out := decodeResult[portInspectOutput](t, res)

	foundSelf := false
	for _, e := range out.Entries {
		if e.Port == tcpAddr.Port && e.PID == myPID {
			foundSelf = true
			if e.ProcessName == "" {
				t.Errorf("expected non-empty process_name for PID %d: %+v", myPID, e)
			}
			break
		}
	}
	if !foundSelf {
		t.Fatalf("expected port_inspect to detect our listener on port %d (PID %d), got %+v", tcpAddr.Port, myPID, out)
	}

	// Invalid port / protocol checks.
	if r, _, _ := mod.handlePortInspect(context.Background(), nil, portInspectInput{Port: 70000}); !r.IsError {
		t.Error("expected port > 65535 to be rejected")
	}
	if r, _, _ := mod.handlePortInspect(context.Background(), nil, portInspectInput{Protocol: "icmp"}); !r.IsError {
		t.Error("expected invalid protocol to be rejected")
	}
}

func TestClipboardToolValidationAndInfo(t *testing.T) {
	base := t.TempDir()
	allowed := filepath.Join(base, "allowed")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	mod := newTestModule(t, allowed)

	// Invalid action rejected.
	if res, _, _ := mod.handleClipboardTool(context.Background(), nil, clipboardInput{Action: "write_evil"}); !res.IsError {
		t.Error("expected invalid clipboard action to be rejected")
	}

	// save_image missing output_path rejected.
	if res, _, _ := mod.handleClipboardTool(context.Background(), nil, clipboardInput{Action: "save_image"}); !res.IsError {
		t.Error("expected save_image without output_path to be rejected")
	}

	// save_image outside allowed roots rejected by pathguard.
	if res, _, _ := mod.handleClipboardTool(context.Background(), nil, clipboardInput{
		Action:     "save_image",
		OutputPath: filepath.Join(outside, "clip.png"),
	}); !res.IsError {
		t.Error("expected save_image outside allowed roots to be rejected")
	}

	// save_image disallowed extension rejected.
	if res, _, _ := mod.handleClipboardTool(context.Background(), nil, clipboardInput{
		Action:     "save_image",
		OutputPath: filepath.Join(allowed, "bad.exe"),
	}); !res.IsError {
		t.Error("expected save_image with .exe extension to be rejected")
	}

	// On Windows, clipboard info should succeed cleanly.
	if runtime.GOOS == "windows" {
		res, _, _ := mod.handleClipboardTool(context.Background(), nil, clipboardInput{Action: "info"})
		_ = decodeResult[clipboardInfoOutput](t, res)
	}
}
