package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/xuri/excelize/v2"
)

func TestAllToolsLiveStdioE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping live binary 15-tool E2E test in -short mode")
	}

	// Build real anvil-mcp binary.
	binName := "anvil-mcp"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(t.TempDir(), binName)
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, string(out))
	}

	// Prepare isolated workspace (allowed) and outside dir (forbidden).
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	e2eWriteFile(t, filepath.Join(outside, "secret.json"), []byte(`{"secret": "nope"}`))

	// Seed files inside workspace for all modules.
	e2eWriteFile(t, filepath.Join(workspace, "go.mod"), []byte("module example.com/e2e\n\ngo 1.26.0\n"))
	e2eWriteFile(t, filepath.Join(workspace, "cmd", "demo", "main.go"), []byte("package main\nfunc main() {}\n"))
	widgetPath := filepath.Join(workspace, "internal", "widget.go")
	e2eWriteFile(t, widgetPath, []byte("package internal\n\n// Widget comment\ntype Widget struct {\n\tTitle string\n}\n\nfunc NewWidget() *Widget {\n\treturn &Widget{Title: \"中文标题\"}\n}\n"))

	jsonCfgPath := filepath.Join(workspace, "settings.json")
	origSettings := "{\n  \"server\": {\n    \"port\": 8080\n  }\n}\n"
	e2eWriteFile(t, jsonCfgPath, []byte(origSettings))

	replaceTarget := filepath.Join(workspace, "notes.txt")
	origNotes := "hello OLD_NAME\n"
	e2eWriteFile(t, replaceTarget, []byte(origNotes))

	// Generate XLSX.
	xlsxPath := filepath.Join(workspace, "data.xlsx")
	xf := excelize.NewFile()
	_ = xf.SetSheetRow("Sheet1", "A1", &[]any{"姓名", "角色"})
	_ = xf.SetSheetRow("Sheet1", "A2", &[]any{"张三", "工程师"})
	if err := xf.SaveAs(xlsxPath); err != nil {
		t.Fatal(err)
	}
	_ = xf.Close()

	// Generate DOCX and ZIP.
	docxPath := filepath.Join(workspace, "spec.docx")
	e2eCreateZip(t, docxPath, map[string][]byte{
		"word/document.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body><w:p><w:r><w:t>E2E需求文档</w:t></w:r></w:p></w:body>
</w:document>`),
	})
	zipPath := filepath.Join(workspace, "bundle.zip")
	e2eCreateZip(t, zipPath, map[string][]byte{
		"hello.txt": []byte("zip-e2e-ok"),
	})

	// Seed real git repo if git is available.
	repoDir := filepath.Join(workspace, "repo")
	hasGit := false
	if _, err := exec.LookPath("git"); err == nil {
		hasGit = true
		if err := os.MkdirAll(repoDir, 0o755); err != nil {
			t.Fatal(err)
		}
		e2eGit(t, repoDir, "init")
		e2eGit(t, repoDir, "config", "user.name", "E2E")
		e2eGit(t, repoDir, "config", "user.email", "e2e@example.com")
		e2eWriteFile(t, filepath.Join(repoDir, "README.md"), []byte("# E2E\n"))
		e2eGit(t, repoDir, "add", "README.md")
		e2eGit(t, repoDir, "commit", "-m", "initial e2e commit")
		e2eWriteFile(t, filepath.Join(repoDir, "README.md"), []byte("# E2E Dirty\n"))
	}

	// Start local HTTP test server and TCP listener.
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"msg":"e2e"}`))
	}))
	defer httpSrv.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen failed: %v", err)
	}
	defer ln.Close()
	listenPort := ln.Addr().(*net.TCPAddr).Port

	// Launch real anvil-mcp binary over stdio.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var stderrBuf bytes.Buffer
	// ./config.yaml in the server's cwd enables the (opt-in) exec module.
	e2eWriteFile(t, filepath.Join(workspace, "config.yaml"), []byte("exec:\n  enabled: true\n"))
	cmd := exec.Command(binPath, "-roots", workspace)
	cmd.Dir = workspace
	cmd.Stderr = &stderrBuf

	client := mcp.NewClient(&mcp.Implementation{Name: "e2e-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("client.Connect failed: %v\nstderr:\n%s", err, stderrBuf.String())
	}
	defer session.Close()

	// Verify every tool is listed.
	expectedTools := []string{
		"anvil_info",
		"file_read",
		"file_edit",
		"file_write",
		"file_find",
		"project_map",
		"code_outline",
		"code_find_symbol",
		"struct_query",
		"struct_patch",
		"table_inspect",
		"doc_extract",
		"fast_search",
		"batch_replace",
		"git_digest",
		"workspace_git_status",
		"git_diff",
		"git_log",
		"git_blame",
		"git_show",
		"http_request",
		"port_inspect",
		"port_kill",
		"env_inspect",
		"file_ops",
		"encoding_tool",
		"code_deps",
		"build_diagnose",
		"run_command",
		"proc_start",
		"proc_status",
		"proc_logs",
		"proc_stop",
		"clipboard_tool",
	}
	listRes, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	listed := make(map[string]bool, len(listRes.Tools))
	for _, tool := range listRes.Tools {
		listed[tool.Name] = true
	}
	if len(listRes.Tools) != len(expectedTools) {
		t.Fatalf("expected %d tools, got %d: %v", len(expectedTools), len(listRes.Tools), listed)
	}
	for _, name := range expectedTools {
		if !listed[name] {
			t.Errorf("missing expected tool %q in tools/list", name)
		}
	}

	callOK := func(tool string, args map[string]any) map[string]any {
		t.Helper()
		res, callErr := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if callErr != nil {
			t.Fatalf("CallTool(%s) protocol error: %v", tool, callErr)
		}
		if res.IsError {
			t.Fatalf("CallTool(%s) returned IsError=true: %s", tool, e2eText(t, res))
		}
		txt := e2eText(t, res)
		if !utf8.ValidString(txt) {
			t.Fatalf("CallTool(%s) returned invalid UTF-8", tool)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(txt), &m); err != nil {
			t.Fatalf("CallTool(%s) returned invalid JSON: %v\nraw: %s", tool, err, txt)
		}
		return m
	}

	// 1. anvil_info
	info := callOK("anvil_info", map[string]any{})
	if regs, ok := info["registered_modules"].([]any); !ok || len(regs) != 8 {
		t.Errorf("anvil_info registered_modules = %v, want 8 modules", info["registered_modules"])
	}
	canonWorkspace, _ := filepath.EvalSymlinks(workspace) // expands 8.3 short names like ADMINI~1
	if ws, _ := info["workspace_root"].(string); !strings.EqualFold(filepath.Clean(ws), filepath.Clean(canonWorkspace)) {
		t.Errorf("workspace_root = %q, want %q (server cwd)", ws, workspace)
	}

	// 2. project_map
	pm := callOK("project_map", map[string]any{"path": workspace})
	if !strings.Contains(pm["tree"].(string), "widget.go") {
		t.Errorf("project_map tree missing widget.go: %v", pm["tree"])
	}

	// 3. code_outline
	co := callOK("code_outline", map[string]any{"path": widgetPath})
	if co["package"] != "internal" {
		t.Errorf("code_outline package = %v, want internal", co["package"])
	}

	// 4. code_find_symbol
	fs := callOK("code_find_symbol", map[string]any{"path": workspace, "symbol": "Widget"})
	if fs["total_hits"].(float64) < 3 {
		t.Errorf("code_find_symbol hits too low: %v", fs)
	}

	// 5. struct_query
	sq := callOK("struct_query", map[string]any{"path": jsonCfgPath, "query": "server.port"})
	if sq["found"] != true || sq["value"] != float64(8080) {
		t.Errorf("struct_query unexpected: %v", sq)
	}

	// 6. struct_patch (default dry_run=true leaves file untouched, then dry_run=false writes)
	spDry := callOK("struct_patch", map[string]any{"path": jsonCfgPath, "query": "server.port", "value": 9090})
	if spDry["dry_run"] != true || spDry["applied"] != false {
		t.Errorf("struct_patch default dry_run unexpected: %v", spDry)
	}
	if b, _ := os.ReadFile(jsonCfgPath); string(b) != origSettings {
		t.Fatal("struct_patch dry_run modified file on disk")
	}
	spLive := callOK("struct_patch", map[string]any{"path": jsonCfgPath, "query": "server.port", "value": 9090, "dry_run": false})
	if spLive["applied"] != true {
		t.Errorf("struct_patch live apply failed: %v", spLive)
	}

	// 7. table_inspect
	ti := callOK("table_inspect", map[string]any{"path": xlsxPath, "search": "张三"})
	if ti["returned_rows"] != float64(1) {
		t.Errorf("table_inspect unexpected: %v", ti)
	}

	// 8. doc_extract (.docx + .zip)
	deDocx := callOK("doc_extract", map[string]any{"path": docxPath})
	if !strings.Contains(deDocx["content"].(string), "E2E需求文档") {
		t.Errorf("doc_extract docx unexpected: %v", deDocx)
	}
	deZip := callOK("doc_extract", map[string]any{"path": zipPath, "entry": "hello.txt"})
	if deZip["content"] != "zip-e2e-ok" {
		t.Errorf("doc_extract zip unexpected: %v", deZip)
	}

	// 9. fast_search
	fsearch := callOK("fast_search", map[string]any{"path": workspace, "query": "中文标题", "glob": "*.go"})
	if fsearch["total_hits"] != float64(1) {
		t.Errorf("fast_search unexpected: %v", fsearch)
	}

	// 10. batch_replace (default dry_run=true untouched, then dry_run=false writes)
	brDry := callOK("batch_replace", map[string]any{"path": replaceTarget, "find": "OLD_NAME", "replace": "NEW_NAME"})
	if brDry["dry_run"] != true || brDry["applied"] != false {
		t.Errorf("batch_replace default dry_run unexpected: %v", brDry)
	}
	if b, _ := os.ReadFile(replaceTarget); string(b) != origNotes {
		t.Fatal("batch_replace dry_run modified file on disk")
	}
	brLive := callOK("batch_replace", map[string]any{"path": replaceTarget, "find": "OLD_NAME", "replace": "NEW_NAME", "dry_run": false})
	if brLive["applied"] != true {
		t.Errorf("batch_replace live apply failed: %v", brLive)
	}

	// 11 & 12. git_digest & workspace_git_status
	if hasGit {
		gd := callOK("git_digest", map[string]any{"path": repoDir})
		if gd["head_commit"] == nil {
			t.Errorf("git_digest missing head_commit: %v", gd)
		}
		gl := callOK("git_log", map[string]any{"path": repoDir})
		if gl["count"].(float64) < 1 {
			t.Errorf("git_log returned no commits: %v", gl)
		}
		wgs := callOK("workspace_git_status", map[string]any{"path": workspace, "dirty_only": true})
		if wgs["returned_repos"] != float64(1) {
			t.Errorf("workspace_git_status unexpected: %v", wgs)
		}
	}

	// 13. http_request
	hr := callOK("http_request", map[string]any{"url": httpSrv.URL})
	if hr["status_code"] != float64(200) || !strings.Contains(hr["body"].(string), "\"ok\": true") {
		t.Errorf("http_request unexpected: %v", hr)
	}

	// 14 & 15. port_inspect & clipboard_tool
	if runtime.GOOS == "windows" {
		pi := callOK("port_inspect", map[string]any{"port": listenPort, "protocol": "tcp"})
		if pi["count"].(float64) < 1 {
			t.Errorf("port_inspect did not find live listener port %d: %v", listenPort, pi)
		}
		_ = callOK("clipboard_tool", map[string]any{"action": "info"})
	}

	// run_command: argument arrays survive the MCP/JSON hop untouched.
	runRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "run_command", Arguments: map[string]any{
		"command": "go", "args": []any{"env", "GOOS"},
	}})
	if err != nil || runRes.IsError || !strings.Contains(e2eText(t, runRes), "exit 0") || !strings.Contains(e2eText(t, runRes), runtime.GOOS) {
		t.Errorf("run_command: %v %s", err, e2eText(t, runRes))
	}
	statusRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "proc_status", Arguments: map[string]any{}})
	if err != nil || !strings.Contains(e2eText(t, statusRes), "no background processes") {
		t.Errorf("proc_status: %v %s", err, e2eText(t, statusRes))
	}

	// File tools: relative paths resolve against the server cwd (workspace).
	fw := callOK("file_write", map[string]any{"path": "notes/todo.md", "content": "- 第一项\n"})
	if fw["created"] != true {
		t.Errorf("file_write: %v", fw)
	}
	fe := callOK("file_edit", map[string]any{"path": "notes/todo.md", "old": "第一项", "new": "第一项\n- 第二项"})
	if fe["applied"] != true {
		t.Errorf("file_edit: %v", fe)
	}
	readRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "file_read", Arguments: map[string]any{"path": "notes/todo.md"}})
	if err != nil || readRes.IsError || !strings.Contains(e2eText(t, readRes), "2\t- 第二项") {
		t.Errorf("file_read: %v %s", err, e2eText(t, readRes))
	}
	ff := callOK("file_find", map[string]any{"pattern": "todo"})
	if ff["total"].(float64) != 1 {
		t.Errorf("file_find: %v", ff)
	}

	// Verify pathguard blocks outside-root access over live stdio.
	blockedRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "struct_query",
		Arguments: map[string]any{"path": filepath.Join(outside, "secret.json")},
	})
	if err != nil {
		t.Fatalf("CallTool outside path protocol error: %v", err)
	}
	if !blockedRes.IsError {
		t.Fatalf("expected pathguard rejection for outside path, got: %s", e2eText(t, blockedRes))
	}

	// Verify startup logs went exclusively to stderr.
	if !strings.Contains(stderrBuf.String(), "[anvil-mcp]") {
		t.Errorf("expected logs on stderr, got: %q", stderrBuf.String())
	}
}

func e2eText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if len(res.Content) != 1 {
		t.Fatalf("len(Content) = %d, want 1", len(res.Content))
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("Content[0] = %T, want *mcp.TextContent", res.Content[0])
	}
	return tc.Text
}

func e2eWriteFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func e2eCreateZip(t *testing.T, dest string, files map[string][]byte) {
	t.Helper()
	f, err := os.Create(dest)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, content := range files {
		w, err := zw.Create(name)
		if err != nil {
			_ = zw.Close()
			_ = f.Close()
			t.Fatal(err)
		}
		if _, err := w.Write(content); err != nil {
			_ = zw.Close()
			_ = f.Close()
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func e2eGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
}
