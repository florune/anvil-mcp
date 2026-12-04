//go:build windows

package winops

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestPortKillHelperProcess is not a real test: it is re-executed as a child
// process that listens on ANVIL_PORT_HELPER until killed.
func TestPortKillHelperProcess(t *testing.T) {
	port := os.Getenv("ANVIL_PORT_HELPER")
	if port == "" {
		t.Skip("helper process")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		os.Exit(3)
	}
	defer ln.Close()
	time.Sleep(2 * time.Minute)
}

func listening(port int) bool {
	c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 200*time.Millisecond)
	if err == nil {
		c.Close()
		return true
	}
	return false
}

func TestPortKill(t *testing.T) {
	root := t.TempDir()
	g, err := security.NewGuard([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	m := New(config.Default().WinOps, config.Default().Security, g)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	cmd := exec.Command(os.Args[0], "-test.run=TestPortKillHelperProcess")
	cmd.Env = append(os.Environ(), "ANVIL_PORT_HELPER="+strconv.Itoa(port))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	deadline := time.Now().Add(10 * time.Second)
	for !listening(port) {
		if time.Now().After(deadline) {
			t.Fatal("helper never listened")
		}
		time.Sleep(100 * time.Millisecond)
	}

	res, _, _ := m.handlePortKill(context.Background(), nil, portKillInput{Port: port})
	text := res.Content[0].(*mcp.TextContent).Text
	var out portKillOutput
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	if !out.PortFree || len(out.Processes) != 1 || out.Processes[0].PID != cmd.Process.Pid || !strings.HasPrefix(out.Processes[0].Result, "stopped") {
		t.Fatalf("unexpected result: %s", text)
	}
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("helper process still running")
	}

	// Nothing listening: reports free with a hint.
	res, _, _ = m.handlePortKill(context.Background(), nil, portKillInput{Port: port})
	if !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "nothing is listening") {
		t.Fatalf("expected nothing-listening hint: %s", res.Content[0].(*mcp.TextContent).Text)
	}

	// The server's own port is never killed.
	self, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	selfPort := self.Addr().(*net.TCPAddr).Port
	res, _, _ = m.handlePortKill(context.Background(), nil, portKillInput{Port: selfPort})
	if !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "anvil-mcp server itself") {
		t.Fatalf("self must be skipped: %s", res.Content[0].(*mcp.TextContent).Text)
	}
}
