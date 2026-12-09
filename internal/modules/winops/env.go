package winops

import (
	"bytes"
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/procjob"
	"github.com/florune/anvil-mcp/internal/textenc"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type envInspectInput struct {
	Which []string `json:"which,omitempty" jsonschema:"Commands to locate everywhere on PATH, e.g. [\"python\", \"node\"] (shows shadowed copies too)"`
	Tools []string `json:"tools,omitempty" jsonschema:"Only check these tools (default: common toolchains: git, go, node, npm, pnpm, yarn, python, pip, java, mvn, gradle, dotnet, cargo, rustc, docker, pwsh, zig)"`
}

type toolInfo struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Version string `json:"version,omitempty"`
	Error   string `json:"error,omitempty"`
}

type pathEntry struct {
	Dir       string `json:"dir"`
	Missing   bool   `json:"missing,omitempty"`
	Duplicate bool   `json:"duplicate,omitempty"`
}

type envInspectOutput struct {
	OS           string              `json:"os"`
	Arch         string              `json:"arch"`
	ANSICodePage int                 `json:"ansi_code_page,omitempty" jsonschema:"936 = GBK: legacy programs read/write Chinese text in GBK"`
	Tools        []toolInfo          `json:"tools"`
	NotFound     []string            `json:"not_found,omitempty"`
	Which        map[string][]string `json:"which,omitempty"`
	Path         []pathEntry         `json:"path"`
	Env          map[string]string   `json:"env,omitempty"`
	Hints        []string            `json:"hints,omitempty"`
}

var defaultTools = []string{"git", "go", "node", "npm", "pnpm", "yarn", "python", "pip", "java", "mvn", "gradle", "dotnet", "cargo", "rustc", "docker", "pwsh", "zig"}

var versionArgs = map[string][]string{
	"go": {"version"}, "java": {"-version"}, "javac": {"-version"}, "zig": {"version"},
	"pwsh": {"-NoProfile", "-Command", "$PSVersionTable.PSVersion.ToString()"},
}

var envVarNames = []string{
	"GOPATH", "GOROOT", "GOPROXY", "GOFLAGS", "GOPRIVATE", "CGO_ENABLED", "JAVA_HOME", "MAVEN_HOME", "GRADLE_HOME",
	"NODE_OPTIONS", "NODE_ENV", "NVM_HOME", "NVM_SYMLINK", "PYTHONPATH", "PYTHONHOME", "VIRTUAL_ENV", "CONDA_DEFAULT_ENV",
	"DOTNET_ROOT", "CARGO_HOME", "RUSTUP_HOME", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY",
}

func (m *Module) registerEnvInspect(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "env_inspect",
		Description: "Use instead of running where/node -v/$env:PATH one by one. One call reports OS, ANSI code page (936 = GBK), which toolchains " +
			"are installed with their path and version, PATH entries flagged as missing or duplicated, every PATH match of chosen commands " +
			"(which, to spot shadowed copies) and development environment variables (proxy credentials masked). Example: {which: [\"python\"]}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Inspect Dev Environment",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleEnvInspect)
}

func (m *Module) handleEnvInspect(ctx context.Context, _ *mcp.CallToolRequest, in envInspectInput) (*mcp.CallToolResult, any, error) {
	out := envInspectOutput{OS: osDescription(), Arch: runtime.GOARCH, ANSICodePage: ansiCodePage(), Tools: []toolInfo{}}

	names := in.Tools
	if len(names) == 0 {
		names = defaultTools
	}
	results := make([]*toolInfo, len(names))
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			results[i] = probeTool(ctx, name)
		}(i, name)
	}
	wg.Wait()
	for i, r := range results {
		if r == nil {
			out.NotFound = append(out.NotFound, names[i])
			continue
		}
		out.Tools = append(out.Tools, *r)
	}

	if len(in.Which) > 0 {
		out.Which = map[string][]string{}
		for _, w := range in.Which {
			out.Which[w] = whichAll(w)
			if len(out.Which[w]) > 1 {
				out.Hints = append(out.Hints, w+" exists in several PATH directories; the first one wins")
			}
		}
	}

	seen := map[string]bool{}
	missing := 0
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		key := strings.ToLower(filepath.Clean(os.ExpandEnv(dir)))
		e := pathEntry{Dir: dir}
		if st, err := os.Stat(os.ExpandEnv(dir)); err != nil || !st.IsDir() {
			e.Missing = true
			missing++
		}
		if seen[key] {
			e.Duplicate = true
		}
		seen[key] = true
		out.Path = append(out.Path, e)
	}
	if missing > 0 {
		out.Hints = append(out.Hints, "some PATH directories do not exist; they are harmless but slow down command lookup")
	}

	out.Env = map[string]string{}
	for _, k := range envVarNames {
		if v := os.Getenv(k); v != "" {
			out.Env[k] = maskSecrets(v)
		}
	}
	if out.ANSICodePage == 936 {
		out.Hints = append(out.Hints, "the system ANSI code page is 936 (GBK): older programs read and write Chinese text as GBK; file_read/file_edit/run_command handle this automatically")
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

func probeTool(ctx context.Context, name string) *toolInfo {
	path, err := exec.LookPath(name)
	if err != nil {
		return nil
	}
	ti := &toolInfo{Name: name, Path: path}
	args := versionArgs[name]
	if args == nil {
		args = []string{"--version"}
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, path, args...)
	procjob.Prepare(cmd)
	cmd.Env = append(os.Environ(), "NO_COLOR=1")
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	if err := cmd.Run(); err != nil && buf.Len() == 0 {
		ti.Error = err.Error()
		return ti
	}
	text, _, derr := textenc.Decode(buf.Bytes())
	if derr != nil {
		text = buf.String()
	}
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			ti.Version = mcpkit.TruncateEllipsis(line, 160)
			break
		}
	}
	return ti
}

// whichAll lists every PATH match for name (honouring PATHEXT on Windows).
func whichAll(name string) []string {
	exts := []string{""}
	if runtime.GOOS == "windows" && filepath.Ext(name) == "" {
		exts = nil
		for _, e := range strings.Split(strings.ToLower(os.Getenv("PATHEXT")), ";") {
			if e != "" {
				exts = append(exts, e)
			}
		}
		if len(exts) == 0 {
			exts = []string{".com", ".exe", ".bat", ".cmd"}
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		for _, e := range exts {
			p := filepath.Join(dir, name+e)
			if st, err := os.Stat(p); err == nil && !st.IsDir() && !seen[strings.ToLower(p)] {
				seen[strings.ToLower(p)] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// maskSecrets hides credentials in proxy URLs (http://user:pass@host).
func maskSecrets(v string) string {
	if u, err := url.Parse(v); err == nil && u.User != nil {
		u.User = url.User("***")
		return u.String()
	}
	return v
}

func osDescription() string {
	if runtime.GOOS == "windows" {
		if v := windowsVersion(); v != "" {
			return v
		}
	}
	return runtime.GOOS
}
