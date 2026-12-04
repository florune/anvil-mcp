package gitops

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const gitCommandTimeout = 15 * time.Second

// Module implements registry.Module for git repository inspection tools.
type Module struct {
	cfg      config.GitConfig
	security config.SecurityConfig
	guard    *security.Guard
}

// New creates a new git inspection module.
func New(cfg config.GitConfig, sec config.SecurityConfig, guard *security.Guard) *Module {
	return &Module{
		cfg:      cfg,
		security: sec,
		guard:    guard,
	}
}

// Name returns the module identifier.
func (m *Module) Name() string {
	return "git"
}

// Register attaches git_digest and workspace_git_status to the MCP server.
func (m *Module) Register(s *mcp.Server) error {
	m.registerGitDigest(s)
	m.registerHistoryTools(s)
	m.registerWorkspaceGitStatus(s)
	return nil
}

// Close releases any resources held by the module.
func (m *Module) Close() error {
	return nil
}

func (m *Module) maxOutputBytes() int {
	if m.security.MaxOutputBytes > 0 {
		return m.security.MaxOutputBytes
	}
	return 49152
}

func runGit(ctx context.Context, dir string, args ...string) (string, string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, gitCommandTimeout)
	defer cancel()

	fullArgs := make([]string, 0, len(args)+2)
	fullArgs = append(fullArgs, "-c", "core.quotepath=false")
	fullArgs = append(fullArgs, args...)

	cmd := exec.CommandContext(cmdCtx, "git", fullArgs...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

type porcelainStatus struct {
	Branch    string
	HeadOID   string
	Upstream  string
	Ahead     int
	Behind    int
	Staged    []string
	Unstaged  []string
	Untracked []string
	Conflicts []string
}

func parsePorcelainV2(raw string) porcelainStatus {
	var st porcelainStatus
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")

	for _, line := range lines {
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "# branch.oid "):
			st.HeadOID = strings.TrimPrefix(line, "# branch.oid ")
		case strings.HasPrefix(line, "# branch.head "):
			st.Branch = strings.TrimPrefix(line, "# branch.head ")
		case strings.HasPrefix(line, "# branch.upstream "):
			st.Upstream = strings.TrimPrefix(line, "# branch.upstream ")
		case strings.HasPrefix(line, "# branch.ab "):
			parts := strings.Fields(strings.TrimPrefix(line, "# branch.ab "))
			for _, p := range parts {
				if strings.HasPrefix(p, "+") {
					if n, err := strconv.Atoi(p[1:]); err == nil {
						st.Ahead = n
					}
				} else if strings.HasPrefix(p, "-") {
					if n, err := strconv.Atoi(p[1:]); err == nil {
						st.Behind = n
					}
				}
			}
		case strings.HasPrefix(line, "1 "):
			// 1 <XY> <sub> <mH> <mI> <mW> <hH> <hI> <path>
			xy, path := parsePorcelainOrdinaryPath(line)
			if len(xy) == 2 && path != "" {
				if xy[0] != '.' {
					st.Staged = append(st.Staged, path)
				}
				if xy[1] != '.' {
					st.Unstaged = append(st.Unstaged, path)
				}
			}
		case strings.HasPrefix(line, "2 "):
			// 2 <XY> <sub> <mH> <mI> <mW> <hH> <hI> <X><score> <path><sep><origPath>
			xy, path := parsePorcelainRenamePath(line)
			if len(xy) == 2 && path != "" {
				if xy[0] != '.' {
					st.Staged = append(st.Staged, path)
				}
				if xy[1] != '.' {
					st.Unstaged = append(st.Unstaged, path)
				}
			}
		case strings.HasPrefix(line, "u "):
			// u <XY> <sub> <m1> <m2> <m3> <mW> <h1> <h2> <h3> <path>
			if path := nthFieldTail(line, 10); path != "" {
				st.Conflicts = append(st.Conflicts, path)
			}
		case strings.HasPrefix(line, "? "):
			st.Untracked = append(st.Untracked, strings.TrimPrefix(line, "? "))
		}
	}
	return st
}

func parsePorcelainOrdinaryPath(line string) (string, string) {
	// Fields 0..7 are space-separated metadata; field 8+ is the path (may contain spaces).
	xy := ""
	if len(line) >= 4 {
		xy = line[2:4]
	}
	return xy, nthFieldTail(line, 8)
}

func parsePorcelainRenamePath(line string) (string, string) {
	xy := ""
	if len(line) >= 4 {
		xy = line[2:4]
	}
	tail := nthFieldTail(line, 9)
	if tab := strings.IndexByte(tail, '\t'); tab >= 0 {
		newPath := tail[:tab]
		origPath := tail[tab+1:]
		return xy, fmt.Sprintf("%s -> %s", origPath, newPath)
	}
	return xy, tail
}

func nthFieldTail(line string, skipSpaces int) string {
	spaces := 0
	for i := 0; i < len(line); i++ {
		if line[i] == ' ' {
			spaces++
			if spaces == skipSpaces {
				if i+1 < len(line) {
					return line[i+1:]
				}
				return ""
			}
		}
	}
	return ""
}
