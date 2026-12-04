package main

import (
	"context"
	"log"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// chooseInitialBase picks the directory relative paths resolve against before
// any client has connected: configured workspace_root, else the process CWD
// when it is inside an allowed root, else the first allowed root.
func chooseInitialBase(cfg *config.Config, guard *security.Guard, cwd string) {
	if ws := cfg.Security.WorkspaceRoot; ws != "" {
		if guard.TrySetBase(ws, "config") {
			return
		}
	}
	if guard.TrySetBase(cwd, "cwd") {
		return
	}
	guard.SetBase("")
}

// rootsSyncer updates the base directory from the client's MCP roots (the
// project the user has open), unless workspace_root is pinned in config.
// Roots are deprecated by SEP-2577 but still sent by many clients during the
// deprecation window; this is best-effort, and tools also hint to pass
// absolute paths whenever the base is only a guess.
type rootsSyncer struct {
	cfg    *config.Config
	guard  *security.Guard
	logger *log.Logger
}

func (r *rootsSyncer) onInitialized(_ context.Context, req *mcp.InitializedRequest) {
	r.sync(req.Session)
}

func (r *rootsSyncer) onRootsChanged(_ context.Context, req *mcp.RootsListChangedRequest) {
	r.sync(req.Session)
}

func (r *rootsSyncer) sync(ss *mcp.ServerSession) {
	if r.cfg.Security.WorkspaceRoot != "" || ss == nil {
		return
	}
	// Capability flags are unreliable across SDK versions (#607), so just ask;
	// clients without roots answer "method not found" immediately.
	// Requests to the client must not block the notification handler.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		res, err := ss.ListRoots(ctx, nil) //nolint:staticcheck // best-effort during the SEP-2577 deprecation window
		if err != nil || res == nil {
			if r.logger != nil {
				r.logger.Printf("client roots unavailable (%v); relative paths resolve against %s", err, r.guard.Base())
			}
			return
		}
		for _, root := range res.Roots {
			if root == nil {
				continue
			}
			dir, ok := fileURIToPath(root.URI)
			if !ok {
				continue
			}
			if !r.guard.TrySetBase(dir, "client_roots") {
				if r.logger != nil {
					r.logger.Printf("ignoring client root %s: not an existing directory inside allowed_roots", dir)
				}
				continue
			}
			{
				if r.logger != nil {
					r.logger.Printf("relative paths now resolve against client root %s", r.guard.Base())
				}
				return
			}
		}
	}()
}

// fileURIToPath converts file:///D:/work or file:///d%3A/work to D:\work.
func fileURIToPath(uri string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil || !strings.EqualFold(u.Scheme, "file") {
		return "", false
	}
	p := u.Path
	if u.Host != "" && !strings.EqualFold(u.Host, "localhost") {
		p = "//" + u.Host + p // UNC share
	}
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	if p == "" {
		return "", false
	}
	return filepath.FromSlash(p), true
}
