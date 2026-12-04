package structured

import (
	"archive/zip"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/florune/anvil-mcp/internal/config"
	"github.com/florune/anvil-mcp/internal/security"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/xuri/excelize/v2"
)

func newTestModule(t *testing.T, root string) *Module {
	t.Helper()
	guard, err := security.NewGuard([]string{root})
	if err != nil {
		t.Fatalf("NewGuard failed: %v", err)
	}
	cfg := config.Default()
	return New(cfg.Structured, cfg.Security, guard)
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

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func boolPtr(v bool) *bool { return &v }

func TestModuleRegisterMCPTools(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root)
	if mod.Name() != "structured" {
		t.Fatalf("Name() = %q, want structured", mod.Name())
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
		t.Fatalf("ListTools failed: %v", err)
	}
	got := map[string]bool{}
	for _, tool := range list.Tools {
		got[tool.Name] = true
	}
	for _, want := range []string{"struct_query", "struct_patch", "table_inspect", "doc_extract"} {
		if !got[want] {
			t.Errorf("expected tool %q to be registered", want)
		}
	}
	if err := mod.Close(); err != nil {
		t.Errorf("Close failed: %v", err)
	}
}

func TestStructQueryAllFormats(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root)

	// JSON
	jsonPath := filepath.Join(root, "config.json")
	writeFile(t, jsonPath, []byte(`{
  "server": { "port": 8080 },
  "items": [ { "name": "alpha" }, { "name": "beta" } ],
  "mcpServers": {
    "anvil": { "command": "anvil-mcp" },
    "fs": { "command": "fs-mcp" }
  },
  "a.b": { "c": "dotted-ok" }
}`))

	res, _, _ := mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: jsonPath, Query: "server.port"})
	out := decodeResult[structQueryOutput](t, res)
	if !out.Found || out.Format != "json" || out.Value != float64(8080) {
		t.Errorf("JSON server.port = %+v", out)
	}

	res, _, _ = mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: jsonPath, Query: "items[1].name"})
	out = decodeResult[structQueryOutput](t, res)
	if !out.Found || out.Value != "beta" {
		t.Errorf("JSON items[1].name = %+v", out)
	}

	res, _, _ = mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: jsonPath, Query: `["a.b"].c`})
	out = decodeResult[structQueryOutput](t, res)
	if !out.Found || out.Value != "dotted-ok" {
		t.Errorf("JSON quoted dotted key = %+v", out)
	}

	res, _, _ = mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: jsonPath, Query: "mcpServers.*.command"})
	out = decodeResult[structQueryOutput](t, res)
	m, ok := out.Value.(map[string]any)
	if !out.Found || !ok || m["anvil"] != "anvil-mcp" || m["fs"] != "fs-mcp" {
		t.Errorf("JSON wildcard query = %+v", out)
	}

	res, _, _ = mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: jsonPath, Query: "does.not.exist"})
	out = decodeResult[structQueryOutput](t, res)
	if out.Found {
		t.Errorf("missing key should return Found=false: %+v", out)
	}

	// YAML
	yamlPath := filepath.Join(root, "app.yaml")
	writeFile(t, yamlPath, []byte("items:\n  - name: first\n  - name: second\n"))
	res, _, _ = mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: yamlPath, Query: "items[*].name"})
	out = decodeResult[structQueryOutput](t, res)
	arr, ok := out.Value.([]any)
	if !out.Found || out.Format != "yaml" || !ok || len(arr) != 2 || arr[0] != "first" || arr[1] != "second" {
		t.Errorf("YAML items[*].name = %+v", out)
	}

	// TOML
	tomlPath := filepath.Join(root, "Cargo.toml")
	writeFile(t, tomlPath, []byte("[package]\nname = \"anvil\"\nedition = \"2021\"\n"))
	res, _, _ = mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: tomlPath, Query: "package.name"})
	out = decodeResult[structQueryOutput](t, res)
	if !out.Found || out.Format != "toml" || out.Value != "anvil" {
		t.Errorf("TOML package.name = %+v", out)
	}

	// .env with BOM, comments, export prefix, quotes
	envPath := filepath.Join(root, ".env.local")
	envContent := "\xEF\xBB\xBF# comment\nexport APP_HOST=localhost # inline comment\nAPP_SECRET=\"hello\\nworld\"\nSINGLE='raw # not comment'\n"
	writeFile(t, envPath, []byte(envContent))

	res, _, _ = mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: envPath})
	out = decodeResult[structQueryOutput](t, res)
	envMap, ok := out.Value.(map[string]any)
	if !out.Found || out.Format != "env" || !ok {
		t.Fatalf("env query failed: %+v", out)
	}
	if envMap["APP_HOST"] != "localhost" || envMap["APP_SECRET"] != "hello\nworld" || envMap["SINGLE"] != "raw # not comment" {
		t.Errorf("unexpected parsed .env map: %#v", envMap)
	}
}

func TestStructPatchSafetyAndFormats(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root)

	// 1. JSON: dry_run omitted MUST default to true and leave disk untouched.
	jsonPath := filepath.Join(root, "settings.json")
	origJSON := "{\n  \"server\": {\n    \"port\": 8080\n  },\n  \"items\": [\"a\", \"b\", \"c\"]\n}\n"
	writeFile(t, jsonPath, []byte(origJSON))

	resDry, _, _ := mod.handleStructPatch(context.Background(), nil, structPatchInput{
		Path:  jsonPath,
		Query: "server.port",
		Value: float64(9090),
	})
	outDry := decodeResult[structPatchOutput](t, resDry)
	if !outDry.DryRun || outDry.Applied || !outDry.Changed || !strings.Contains(outDry.Diff, "-    \"port\": 8080") || !strings.Contains(outDry.Diff, "+    \"port\": 9090") {
		t.Fatalf("unexpected dry_run output: %+v", outDry)
	}
	afterDryBytes, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterDryBytes) != origJSON {
		t.Fatalf("dry_run=true modified file on disk!\ngot:\n%s", string(afterDryBytes))
	}

	// Apply with explicit dry_run=false.
	resApply, _, _ := mod.handleStructPatch(context.Background(), nil, structPatchInput{
		Path:   jsonPath,
		Query:  "server.port",
		Value:  float64(9090),
		DryRun: boolPtr(false),
	})
	outApply := decodeResult[structPatchOutput](t, resApply)
	if outApply.DryRun || !outApply.Applied || !outApply.Changed {
		t.Fatalf("unexpected apply output: %+v", outApply)
	}

	// Verify delete on array element.
	resDel, _, _ := mod.handleStructPatch(context.Background(), nil, structPatchInput{
		Path:   jsonPath,
		Query:  "items[1]",
		Delete: true,
		DryRun: boolPtr(false),
	})
	outDel := decodeResult[structPatchOutput](t, resDel)
	if !outDel.Applied {
		t.Fatalf("expected delete applied: %+v", outDel)
	}
	qRes, _, _ := mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: jsonPath, Query: "items"})
	qOut := decodeResult[structQueryOutput](t, qRes)
	arr := qOut.Value.([]any)
	if len(arr) != 2 || arr[0] != "a" || arr[1] != "c" {
		t.Errorf("items after delete = %v, want [a c]", arr)
	}

	// 2. YAML: creates intermediate nested map and writes cleanly.
	yamlPath := filepath.Join(root, "svc.yaml")
	writeFile(t, yamlPath, []byte("name: demo\n"))
	resYAML, _, _ := mod.handleStructPatch(context.Background(), nil, structPatchInput{
		Path:   yamlPath,
		Query:  "db.pool.max_open",
		Value:  float64(25),
		DryRun: boolPtr(false),
	})
	outYAML := decodeResult[structPatchOutput](t, resYAML)
	if !outYAML.Applied {
		t.Fatalf("YAML patch not applied: %+v", outYAML)
	}
	qYAML, _, _ := mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: yamlPath, Query: "db.pool.max_open"})
	if decodeResult[structQueryOutput](t, qYAML).Value != float64(25) {
		t.Errorf("YAML patched value not persisted properly")
	}

	// 3. TOML: updates integer cleanly without float ".0".
	tomlPath := filepath.Join(root, "app.toml")
	writeFile(t, tomlPath, []byte("[server]\nport = 3000\n"))
	resTOML, _, _ := mod.handleStructPatch(context.Background(), nil, structPatchInput{
		Path:   tomlPath,
		Query:  "server.port",
		Value:  float64(4000),
		DryRun: boolPtr(false),
	})
	outTOML := decodeResult[structPatchOutput](t, resTOML)
	if !outTOML.Applied || strings.Contains(outTOML.Diff, "4000.0") {
		t.Fatalf("TOML patch unexpected: %+v", outTOML)
	}
	tomlRaw, _ := os.ReadFile(tomlPath)
	if !strings.Contains(string(tomlRaw), "port = 4000") {
		t.Errorf("TOML file content unexpected:\n%s", string(tomlRaw))
	}

	// Wildcards are rejected; nested paths are rejected for .env files.
	if res, _, _ := mod.handleStructPatch(context.Background(), nil, structPatchInput{Path: jsonPath, Query: "items[*]", Value: 1}); !res.IsError {
		t.Error("expected error for wildcard in struct_patch")
	}
	envPath := filepath.Join(root, ".env")
	writeFile(t, envPath, []byte("A=1\n"))
	if res, _, _ := mod.handleStructPatch(context.Background(), nil, structPatchInput{Path: envPath, Query: "A.b", Value: "2"}); !res.IsError {
		t.Error("expected error for nested .env path")
	}
}

func TestTableInspectXLSXAndCSV(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root)

	// Generate multi-sheet XLSX with Chinese headers + duplicate/blank headers.
	xlsxPath := filepath.Join(root, "report.xlsx")
	f := excelize.NewFile()
	defer f.Close()

	// Sheet1
	_ = f.SetSheetRow("Sheet1", "A1", &[]any{"姓名", "部门", "", "部门"})
	_ = f.SetSheetRow("Sheet1", "A2", &[]any{"张三", "研发部", "P6", "核心组"})
	_ = f.SetSheetRow("Sheet1", "A3", &[]any{"李四", "测试部", "P5", "QA"})
	_ = f.SetSheetRow("Sheet1", "A4", &[]any{"王五", "研发部", "P7", "架构组"})

	// Sheet2
	idx2, err := f.NewSheet("Summary")
	if err != nil {
		t.Fatal(err)
	}
	_ = f.SetSheetRow("Summary", "A1", &[]any{"Metric", "Value"})
	_ = f.SetSheetRow("Summary", "A2", &[]any{"Revenue", "1000"})
	_ = idx2

	if err := f.SaveAs(xlsxPath); err != nil {
		t.Fatalf("SaveAs xlsx failed: %v", err)
	}
	_ = f.Close()

	// Search + pagination on default sheet.
	res, _, _ := mod.handleTableInspect(context.Background(), nil, tableInspectInput{
		Path:    xlsxPath,
		Search:  "研发",
		Columns: []string{"姓名", "col_3", "部门_2"},
		Offset:  0,
		Limit:   1,
	})
	out := decodeResult[tableInspectOutput](t, res)
	if out.Format != "xlsx" || out.ActiveSheet != "Sheet1" || len(out.Sheets) != 2 {
		t.Fatalf("unexpected xlsx metadata: %+v", out)
	}
	if out.TotalRows != 3 || out.MatchedRows != 2 || out.ReturnedRows != 1 || !out.Truncated {
		t.Errorf("unexpected row counts: %+v", out)
	}
	if out.Rows[0]["姓名"] != "张三" || out.Rows[0]["col_3"] != "P6" || out.Rows[0]["部门_2"] != "核心组" {
		t.Errorf("unexpected row[0]: %+v", out.Rows[0])
	}

	// Explicit second sheet.
	res2, _, _ := mod.handleTableInspect(context.Background(), nil, tableInspectInput{
		Path:  xlsxPath,
		Sheet: "Summary",
	})
	out2 := decodeResult[tableInspectOutput](t, res2)
	if out2.ActiveSheet != "Summary" || out2.ReturnedRows != 1 || out2.Rows[0]["Metric"] != "Revenue" {
		t.Errorf("unexpected Summary sheet output: %+v", out2)
	}

	// UTF-8 BOM CSV (Excel export).
	csvPath := filepath.Join(root, "users.csv")
	csvData := "\xEF\xBB\xBFName,Role,City\r\nAlice,Engineer,Shanghai\r\nBob,Designer,Beijing\r\n"
	writeFile(t, csvPath, []byte(csvData))

	resCSV, _, _ := mod.handleTableInspect(context.Background(), nil, tableInspectInput{
		Path:   csvPath,
		Search: "shanghai",
	})
	outCSV := decodeResult[tableInspectOutput](t, resCSV)
	if outCSV.Format != "csv" || outCSV.Headers[0] != "Name" || outCSV.MatchedRows != 1 || outCSV.Rows[0]["Name"] != "Alice" {
		t.Errorf("unexpected BOM CSV output: %+v", outCSV)
	}
}

func TestDocExtractDocxZipAndMalformedPDF(t *testing.T) {
	root := t.TempDir()
	mod := newTestModule(t, root)

	// 1. Valid .docx with paragraphs and table.
	docxPath := filepath.Join(root, "spec.docx")
	createZipArchive(t, docxPath, map[string][]byte{
		"word/document.xml": []byte(`<?xml version="1.0" encoding="UTF-8"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
  <w:body>
    <w:p><w:r><w:t>项目需求文档</w:t></w:r></w:p>
    <w:tbl>
      <w:tr>
        <w:tc><w:p><w:r><w:t>模块</w:t></w:r></w:p></w:tc>
        <w:tc><w:p><w:r><w:t>状态</w:t></w:r></w:p></w:tc>
      </w:tr>
      <w:tr>
        <w:tc><w:p><w:r><w:t>API</w:t></w:r></w:p></w:tc>
        <w:tc><w:p><w:r><w:t>完成</w:t></w:r></w:p></w:tc>
      </w:tr>
    </w:tbl>
  </w:body>
</w:document>`),
	})

	resDocx, _, _ := mod.handleDocExtract(context.Background(), nil, docExtractInput{Path: docxPath})
	outDocx := decodeResult[docExtractOutput](t, resDocx)
	if outDocx.Format != "docx" || !strings.Contains(outDocx.Content, "项目需求文档") || !strings.Contains(outDocx.Content, "| 模块 | 状态 |") || !strings.Contains(outDocx.Content, "| API | 完成 |") {
		t.Errorf("unexpected docx extract: %+v", outDocx)
	}

	// 2. ZIP listing, member extraction, binary rejection, traversal rejection, anti-Zip-Bomb cap.
	zipPath := filepath.Join(root, "bundle.zip")
	bombPayload := strings.Repeat("高压缩比中文测试数据🔥", 20000) // ~560 KB uncompressed, compresses to a few KB
	createZipArchive(t, zipPath, map[string][]byte{
		"docs/readme.txt": []byte("Hello from zip!"),
		"bin/raw.dat":     {0x89, 0x50, 0x4E, 0x47, 0x00, 0x01, 0x02},
		"bomb.txt":        []byte(bombPayload),
	})

	// List entries.
	resList, _, _ := mod.handleDocExtract(context.Background(), nil, docExtractInput{Path: zipPath})
	outList := decodeResult[docExtractOutput](t, resList)
	if outList.Format != "zip" || outList.TotalEntries != 3 || len(outList.Entries) != 3 {
		t.Fatalf("unexpected zip list: %+v", outList)
	}

	// Extract normal text entry.
	resEntry, _, _ := mod.handleDocExtract(context.Background(), nil, docExtractInput{Path: zipPath, Entry: "docs/readme.txt"})
	outEntry := decodeResult[docExtractOutput](t, resEntry)
	if outEntry.Content != "Hello from zip!" || outEntry.Truncated {
		t.Errorf("unexpected zip entry extract: %+v", outEntry)
	}

	// Anti-Zip-Bomb & UTF-8 safe cap.
	resBomb, _, _ := mod.handleDocExtract(context.Background(), nil, docExtractInput{
		Path:     zipPath,
		Entry:    "bomb.txt",
		MaxBytes: 120,
	})
	outBomb := decodeResult[docExtractOutput](t, resBomb)
	if !outBomb.Truncated || len(outBomb.Content) > 120 || !utf8.ValidString(outBomb.Content) {
		t.Errorf("anti-zip-bomb truncation failed: truncated=%v len=%d validUTF8=%v", outBomb.Truncated, len(outBomb.Content), utf8.ValidString(outBomb.Content))
	}

	// Binary entry rejected.
	if resBin, _, _ := mod.handleDocExtract(context.Background(), nil, docExtractInput{Path: zipPath, Entry: "bin/raw.dat"}); !resBin.IsError {
		t.Error("expected binary zip entry preview to return error")
	}

	// Traversal and absolute zip entry paths rejected.
	if resTrav, _, _ := mod.handleDocExtract(context.Background(), nil, docExtractInput{Path: zipPath, Entry: "../etc/passwd"}); !resTrav.IsError {
		t.Error("expected .. zip entry to be rejected")
	}
	if resAbs, _, _ := mod.handleDocExtract(context.Background(), nil, docExtractInput{Path: zipPath, Entry: "/etc/passwd"}); !resAbs.IsError {
		t.Error("expected absolute zip entry to be rejected")
	}

	// 3. Malformed PDF must fail gracefully without panicking.
	badPDF := filepath.Join(root, "corrupt.pdf")
	writeFile(t, badPDF, []byte("%PDF-1.7\nthis is definitely not a valid pdf xref table\x00\xff"))
	resPDF, _, _ := mod.handleDocExtract(context.Background(), nil, docExtractInput{Path: badPDF})
	if !resPDF.IsError {
		t.Errorf("expected malformed PDF to return IsError=true, got: %s", resultText(t, resPDF))
	}
}

func TestStructuredSecurityGuardrails(t *testing.T) {
	base := t.TempDir()
	allowed := filepath.Join(base, "allowed")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	outJSON := filepath.Join(outside, "secret.json")
	outCSV := filepath.Join(outside, "secret.csv")
	outZip := filepath.Join(outside, "secret.zip")
	writeFile(t, outJSON, []byte(`{"secret": true}`))
	writeFile(t, outCSV, []byte("a,b\n1,2\n"))
	createZipArchive(t, outZip, map[string][]byte{"a.txt": []byte("hi")})

	mod := newTestModule(t, allowed)
	if res, _, _ := mod.handleStructQuery(context.Background(), nil, structQueryInput{Path: outJSON}); !res.IsError {
		t.Error("struct_query must reject outside path")
	}
	if res, _, _ := mod.handleStructPatch(context.Background(), nil, structPatchInput{Path: outJSON, Query: "secret", Value: false}); !res.IsError {
		t.Error("struct_patch must reject outside path")
	}
	if res, _, _ := mod.handleTableInspect(context.Background(), nil, tableInspectInput{Path: outCSV}); !res.IsError {
		t.Error("table_inspect must reject outside path")
	}
	if res, _, _ := mod.handleDocExtract(context.Background(), nil, docExtractInput{Path: outZip}); !res.IsError {
		t.Error("doc_extract must reject outside path")
	}
}

func createZipArchive(t *testing.T, dest string, files map[string][]byte) {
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
