package winops

import (
	"context"
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestEnvInspect(t *testing.T) {
	g, err := security.NewGuard([]string{t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	m := New(config.Default().WinOps, config.Default().Security, g)
	t.Setenv("HTTPS_PROXY", "http://bob:secret@proxy.local:8080")
	res, _, _ := m.handleEnvInspect(context.Background(), nil, envInspectInput{Tools: []string{"go", "definitely-not-a-tool-xyz"}, Which: []string{"go"}})
	text := res.Content[0].(*mcp.TextContent).Text
	var out envInspectOutput
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%v: %s", err, text)
	}
	if len(out.Tools) != 1 || out.Tools[0].Name != "go" || !strings.Contains(out.Tools[0].Version, "go version") {
		t.Fatalf("go tool: %+v", out.Tools)
	}
	if len(out.NotFound) != 1 || out.NotFound[0] != "definitely-not-a-tool-xyz" {
		t.Errorf("not_found: %v", out.NotFound)
	}
	if len(out.Which["go"]) < 1 || len(out.Path) == 0 {
		t.Errorf("which/path: %+v %d", out.Which, len(out.Path))
	}
	if strings.Contains(out.Env["HTTPS_PROXY"], "secret") || !strings.Contains(out.Env["HTTPS_PROXY"], "proxy.local") {
		t.Errorf("proxy credentials must be masked: %q", out.Env["HTTPS_PROXY"])
	}
	if runtime.GOOS == "windows" && (out.ANSICodePage == 0 || !strings.HasPrefix(out.OS, "Windows")) {
		t.Errorf("windows details: %+v", out)
	}
}
