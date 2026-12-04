package main

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tool profiles limit how many tools a model sees. Fewer, well-chosen tools
// make weaker models pick the right one; "full" exposes everything.
// Names of tools that do not exist (yet) are ignored.
var profileTools = map[string][]string{
	"minimal": {
		"anvil_info", "project_map", "code_outline", "code_find_symbol", "fast_search",
		"file_read", "file_edit", "file_write", "file_find", "run_command",
	},
	"dev": {
		"anvil_info", "project_map", "code_outline", "code_find_symbol", "fast_search", "batch_replace",
		"file_read", "file_edit", "file_write", "file_find", "file_ops",
		"run_command", "proc_start", "proc_status", "proc_logs", "proc_stop",
		"struct_query", "struct_patch", "table_inspect", "doc_extract",
		"git_digest", "git_diff", "git_log", "git_blame", "git_show", "workspace_git_status",
		"http_request", "port_inspect", "port_kill", "env_inspect", "build_diagnose", "encoding_tool", "code_deps",
	},
}

// alwaysExposed tools survive every profile and disabled_tools.
var alwaysExposed = map[string]bool{"anvil_info": true}

// applyProfile removes tools that the profile/disabled list excludes and
// returns the sorted names of the tools that remain exposed.
func applyProfile(server *mcp.Server, profile string, disabled []string) ([]string, error) {
	registered, err := listToolNames(server)
	if err != nil {
		return nil, err
	}
	profile = strings.ToLower(strings.TrimSpace(profile))
	var allow map[string]bool
	if profile != "" && profile != "full" {
		names, ok := profileTools[profile]
		if !ok {
			return nil, fmt.Errorf("unknown profile %q (valid: minimal, dev, full)", profile)
		}
		allow = make(map[string]bool, len(names))
		for _, n := range names {
			allow[n] = true
		}
	}
	deny := make(map[string]bool, len(disabled))
	for _, n := range disabled {
		deny[strings.TrimSpace(n)] = true
	}

	var remove, keep []string
	for _, n := range registered {
		if alwaysExposed[n] || ((allow == nil || allow[n]) && !deny[n]) {
			keep = append(keep, n)
		} else {
			remove = append(remove, n)
		}
	}
	if len(remove) > 0 {
		server.RemoveTools(remove...)
	}
	sort.Strings(keep)
	return keep, nil
}

// listToolNames asks the server for its tools over an in-memory session, so
// the result always matches what clients actually see.
func listToolNames(server *mcp.Server) ([]string, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		return nil, err
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "anvil-profile", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		return nil, err
	}
	defer cs.Close()
	var names []string
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		names = append(names, tool.Name)
	}
	return names, nil
}
