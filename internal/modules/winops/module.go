package winops

import (
	"context"
	"net"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultPortLimit = 50
	maxPortLimitCap  = 200
)

// Module implements registry.Module for Windows local developer diagnostics tools.
type Module struct {
	cfg      config.WinOpsConfig
	security config.SecurityConfig
	guard    *security.Guard
}

// New creates a new Windows local developer tools module.
func New(cfg config.WinOpsConfig, sec config.SecurityConfig, guard *security.Guard) *Module {
	return &Module{
		cfg:      cfg,
		security: sec,
		guard:    guard,
	}
}

// Name returns the module identifier.
func (m *Module) Name() string {
	return "winops"
}

// Register attaches port_inspect and clipboard_tool to the MCP server.
func (m *Module) Register(s *mcp.Server) error {
	m.registerPortInspect(s)
	m.registerPortKill(s)
	m.registerEnvInspect(s)
	m.registerClipboardTool(s)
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

// --- port_inspect ---

type portInspectInput struct {
	Port     int    `json:"port,omitempty" jsonschema:"Port number to inspect (0 lists active listening ports; 1-65535 filters to that exact local port)"`
	Protocol string `json:"protocol,omitempty" jsonschema:"Protocol filter: tcp (default), udp, or all"`
	Limit    int    `json:"limit,omitempty" jsonschema:"Maximum port entries to return (default 50, max 200)"`
}

type portEntry struct {
	Protocol    string `json:"protocol"`
	LocalAddr   string `json:"local_addr"`
	Port        int    `json:"port"`
	State       string `json:"state,omitempty"`
	PID         int    `json:"pid"`
	ProcessName string `json:"process_name,omitempty"`
	CommandLine string `json:"command_line,omitempty"`
}

type portInspectOutput struct {
	Protocol   string      `json:"protocol"`
	PortFilter int         `json:"port_filter"`
	Count      int         `json:"count"`
	Truncated  bool        `json:"truncated"`
	Entries    []portEntry `json:"entries"`
}

func (m *Module) registerPortInspect(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "port_inspect",
		Description: "Inspect local listening ports or find which process owns a specific port (PID, process name, and command line) " +
			"in a single structured call without chaining netstat and PowerShell/tasklist commands.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Inspect Local Ports",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handlePortInspect)
}

func (m *Module) handlePortInspect(ctx context.Context, _ *mcp.CallToolRequest, in portInspectInput) (*mcp.CallToolResult, any, error) {
	if in.Port < 0 || in.Port > 65535 {
		return mcpkit.Error("invalid port %d: must be between 0 and 65535", in.Port), nil, nil
	}

	proto := strings.ToLower(strings.TrimSpace(in.Protocol))
	if proto == "" {
		proto = "tcp"
	}
	if proto != "tcp" && proto != "udp" && proto != "all" {
		return mcpkit.Error("invalid protocol %q: must be \"tcp\", \"udp\", or \"all\"", in.Protocol), nil, nil
	}

	limit := in.Limit
	if limit <= 0 {
		limit = defaultPortLimit
	}
	if limit > maxPortLimitCap {
		limit = maxPortLimitCap
	}

	out, err := inspectPorts(ctx, in.Port, proto, limit)
	if err != nil {
		return mcpkit.Error("port_inspect failed: %v", err), nil, nil
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

// parseNetstatOutput parses `netstat -ano` output into filtered port entries.
func parseNetstatOutput(raw string, portFilter int, protoFilter string) []portEntry {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var entries []portEntry

	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		proto := strings.ToLower(fields[0])
		if proto != "tcp" && proto != "udp" {
			continue
		}
		if protoFilter != "all" && proto != protoFilter {
			continue
		}

		localEndpoint := fields[1]
		var state string
		var pidStr string
		if proto == "tcp" {
			if len(fields) < 5 {
				continue
			}
			state = strings.ToUpper(fields[3])
			pidStr = fields[4]
		} else {
			// UDP has no state column: UDP <local> <foreign> <pid>
			state = "BOUND"
			pidStr = fields[len(fields)-1]
		}

		addr, port, ok := splitEndpoint(localEndpoint)
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(pidStr)
		if err != nil {
			continue
		}

		if portFilter > 0 {
			if port != portFilter {
				continue
			}
		} else {
			// Default mode (port == 0): show active listening TCP ports and bound UDP ports.
			if proto == "tcp" && state != "LISTENING" {
				continue
			}
			if port <= 0 {
				continue
			}
		}

		entries = append(entries, portEntry{
			Protocol:  strings.ToUpper(proto),
			LocalAddr: addr,
			Port:      port,
			State:     state,
			PID:       pid,
		})
	}
	return entries
}

func splitEndpoint(ep string) (addr string, port int, ok bool) {
	host, portStr, err := net.SplitHostPort(ep)
	if err != nil {
		// Fallback for endpoints like "*:*" or unbracketed forms.
		idx := strings.LastIndexByte(ep, ':')
		if idx <= 0 || idx+1 >= len(ep) {
			return "", 0, false
		}
		host = ep[:idx]
		portStr = ep[idx+1:]
	}
	p, err := strconv.Atoi(portStr)
	if err != nil {
		return "", 0, false
	}
	return host, p, true
}

// --- clipboard_tool ---

type clipboardInput struct {
	Action     string `json:"action" jsonschema:"Clipboard action: info, read_text, or save_image"`
	OutputPath string `json:"output_path,omitempty" jsonschema:"Target file path inside allowed roots (required for save_image; allowed extensions: .png, .jpg, .jpeg, .bmp)"`
}

type clipboardInfoOutput struct {
	HasText     bool `json:"has_text"`
	TextLength  int  `json:"text_length"`
	HasImage    bool `json:"has_image"`
	ImageWidth  int  `json:"image_width,omitempty"`
	ImageHeight int  `json:"image_height,omitempty"`
	HasFiles    bool `json:"has_files"`
	FileCount   int  `json:"file_count,omitempty"`
}

type clipboardTextOutput struct {
	HasText   bool   `json:"has_text"`
	Length    int    `json:"length"`
	Truncated bool   `json:"truncated,omitempty"`
	Text      string `json:"text"`
}

type clipboardSaveOutput struct {
	Saved     bool   `json:"saved"`
	Path      string `json:"path"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	SizeBytes int64  `json:"size_bytes"`
}

var allowedImageExts = map[string]struct{}{
	".png":  {},
	".jpg":  {},
	".jpeg": {},
	".bmp":  {},
}

func (m *Module) registerClipboardTool(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "clipboard_tool",
		Description: "Inspect Windows clipboard metadata (info), read clipboard text (read_text), or save a clipboard screenshot/image " +
			"to an allowed file path (save_image with .png, .jpg, .jpeg, or .bmp).",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Windows Clipboard Tool",
			ReadOnlyHint:    false,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  false,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleClipboardTool)
}

func (m *Module) handleClipboardTool(ctx context.Context, _ *mcp.CallToolRequest, in clipboardInput) (*mcp.CallToolResult, any, error) {
	action := strings.ToLower(strings.TrimSpace(in.Action))
	switch action {
	case "info":
		out, err := clipboardInfo(ctx)
		if err != nil {
			return mcpkit.Error("clipboard info failed: %v", err), nil, nil
		}
		return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil

	case "read_text":
		out, err := clipboardReadText(ctx, m.maxOutputBytes())
		if err != nil {
			return mcpkit.Error("clipboard read_text failed: %v", err), nil, nil
		}
		return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil

	case "save_image":
		if strings.TrimSpace(in.OutputPath) == "" {
			return mcpkit.Error("output_path is required for action \"save_image\""), nil, nil
		}
		resolved, err := m.guard.ResolveForWrite(in.OutputPath)
		if err != nil {
			return mcpkit.Error("invalid output_path: %v", err), nil, nil
		}
		ext := strings.ToLower(filepath.Ext(resolved))
		if _, ok := allowedImageExts[ext]; !ok {
			return mcpkit.Error("unsupported image extension %q (allowed: .png, .jpg, .jpeg, .bmp)", ext), nil, nil
		}
		out, err := clipboardSaveImage(ctx, resolved)
		if err != nil {
			return mcpkit.Error("clipboard save_image failed: %v", err), nil, nil
		}
		return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil

	default:
		return mcpkit.Error("invalid action %q: must be \"info\", \"read_text\", or \"save_image\"", in.Action), nil, nil
	}
}
