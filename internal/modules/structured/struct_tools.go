package structured

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/florune/anvil-mcp/internal/fsutil"
	"github.com/florune/anvil-mcp/internal/mcpkit"
	"github.com/florune/anvil-mcp/internal/textdiff"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pelletier/go-toml/v2"
	"gopkg.in/yaml.v3"
)

type structQueryInput struct {
	Path   string `json:"path" jsonschema:"Path to JSON, YAML, TOML, or .env file inside allowed roots"`
	Query  string `json:"query,omitempty" jsonschema:"Dot/bracket path expression (e.g. server.port, items[0].name, mcpServers.*, [\"a.b\"].c); empty returns root"`
	Format string `json:"format,omitempty" jsonschema:"Optional format override: json, yaml, toml, or env (auto-detected from filename if omitted)"`
}

type structQueryOutput struct {
	File   string `json:"file"`
	Format string `json:"format"`
	Query  string `json:"query"`
	Found  bool   `json:"found"`
	Value  any    `json:"value,omitempty"`
	// Miss explains a not-found query: what exists and the closest key.
	Miss *queryMiss `json:"miss,omitempty"`
}

type structPatchInput struct {
	Path   string    `json:"path" jsonschema:"Existing JSON, JSONC, YAML, TOML or .env file"`
	Ops    []patchOp `json:"ops,omitempty" jsonschema:"Several changes applied in order in one call: [{op: set|delete|append, path, value}]. All succeed or nothing is written"`
	Query  string    `json:"query,omitempty" jsonschema:"Single change: dot/bracket path to set or delete (e.g. server.port, items[1].enabled, [\"a.b\"].c)"`
	Value  any       `json:"value,omitempty" jsonschema:"New value to set at query path (ignored when delete is true)"`
	Delete bool      `json:"delete,omitempty" jsonschema:"If true, delete the target key or array element instead of setting value"`
	DryRun *bool     `json:"dry_run,omitempty" jsonschema:"Preview diff without modifying disk (defaults to true; explicitly pass false to apply)"`
	Format string    `json:"format,omitempty" jsonschema:"Optional format override: json, yaml, or toml (auto-detected from extension if omitted)"`
}

type structPatchOutput struct {
	File     string   `json:"file"`
	Format   string   `json:"format"`
	Query    string   `json:"query"`
	DryRun   bool     `json:"dry_run"`
	Applied  bool     `json:"applied"`
	Changed  bool     `json:"changed"`
	Mode     string   `json:"mode" jsonschema:"surgical (only target bytes edited) or rewrite (file re-serialized)"`
	Warnings []string `json:"warnings,omitempty"`
	Hints    []string `json:"hints,omitempty"`
	Diff     string   `json:"diff"`
}

func (m *Module) registerStructQuery(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "struct_query",
		Description: "Prefer this over reading entire config files or running PowerShell/Python/jq/yq one-liners. " +
			"Queries JSON, YAML, TOML, and .env files using dot/bracket paths (e.g. server.port, items[0].name, mcpServers.*, [\"a.b\"].c).",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Query Structured Config",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleStructQuery)
}

func (m *Module) registerStructPatch(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "struct_patch",
		Description: "Use instead of hand-editing config files or PowerShell/jq/yq. Sets, deletes or appends values in JSON, JSONC (comments allowed), YAML, TOML or .env files " +
			"by editing only the target bytes, so key order, indentation, comments and quotes stay untouched and the diff is minimal. Missing parent keys are created; " +
			"several changes go in one call via ops (all or nothing). Defaults to dry_run=true (returns a diff only); call again with dry_run=false to write. " +
			"Example: {path: \"package.json\", query: \"scripts.build\", value: \"vite build\"} or {path: \".env\", ops: [{op: \"set\", path: \"PORT\", value: \"9090\"}]}.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Patch Structured Config",
			ReadOnlyHint:    false,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  false,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleStructPatch)
}

func (m *Module) handleStructQuery(_ context.Context, _ *mcp.CallToolRequest, in structQueryInput) (*mcp.CallToolResult, any, error) {
	resolved, err := m.guard.ResolveExisting(in.Path)
	if err != nil {
		return mcpkit.Error("invalid path: %v", err), nil, nil
	}

	format, err := detectStructFormat(resolved, in.Format, true)
	if err != nil {
		return mcpkit.Error("%v", err), nil, nil
	}

	data, _, err := m.readFileLimited(resolved)
	if err != nil {
		return mcpkit.Error("read file: %v", err), nil, nil
	}

	doc, err := parseStructured(data, format)
	if err != nil {
		return mcpkit.Error("parse %s file %q: %v", format, filepath.Base(resolved), err), nil, nil
	}

	tokens, err := parsePathExpr(in.Query)
	if err != nil {
		return mcpkit.Error("invalid query: %v", err), nil, nil
	}

	val, found := evalQuery(doc, tokens)
	out := structQueryOutput{
		File:   resolved,
		Format: format,
		Query:  in.Query,
		Found:  found,
		Value:  val,
	}
	if !found {
		out.Miss = diagnoseMiss(doc, tokens)
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

func (m *Module) handleStructPatch(_ context.Context, _ *mcp.CallToolRequest, in structPatchInput) (*mcp.CallToolResult, any, error) {
	resolved, err := m.guard.ResolveExisting(in.Path)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}
	// Extra write-target verification (rejects dangling symlinks / boundary issues).
	if _, err := m.guard.ResolveForWrite(resolved); err != nil {
		return mcpkit.Error("write path rejected: %v", err), nil, nil
	}
	format, err := detectStructFormat(resolved, in.Format, true)
	if err != nil {
		return mcpkit.ErrorWithHints(err.Error()), nil, nil
	}

	ops := append([]patchOp(nil), in.Ops...)
	if strings.TrimSpace(in.Query) != "" {
		op := patchOp{Op: "set", Path: in.Query, Value: in.Value}
		if in.Delete {
			op.Op = "delete"
		}
		ops = append([]patchOp{op}, ops...)
	}
	if len(ops) == 0 {
		return mcpkit.ErrorWithHints("nothing to change", "pass query + value (or delete: true), or ops: [{op, path, value}] for several changes"), nil, nil
	}

	dryRun := true
	if in.DryRun != nil {
		dryRun = *in.DryRun
	}
	origBytes, info, err := m.readFileLimited(resolved)
	if err != nil {
		return mcpkit.Error("read file: %v", err), nil, nil
	}

	mode := "surgical"
	var warnings, hints []string
	cur := origBytes
	for i, op := range ops {
		next, res, err := applyPatchOp(cur, format, op)
		if err != nil {
			label := fmt.Sprintf("op %d (%s %s)", i+1, opName(op), op.Path)
			if len(ops) == 1 {
				label = fmt.Sprintf("%s %s", opName(op), op.Path)
			}
			return mcpkit.ErrorWithHints(fmt.Sprintf("%s: %v", label, err), "nothing was written; struct_query shows the current structure"), nil, nil
		}
		if res.rewrite && mode != "rewrite" {
			mode = "rewrite"
			warnings = append(warnings, "formatting_changed: a TOML change could not be applied in place, so the whole file was re-serialized; comments, key order and quote styles may be lost. Review the diff before applying.")
		}
		if res.note != "" {
			hints = append(hints, res.note)
		}
		cur = next
	}
	newBytes := cur

	// Re-parse output to verify syntactic validity before writing.
	if _, err := parseStructured(newBytes, format); err != nil {
		return mcpkit.Error("syntax validation failed after patch: %v", err), nil, nil
	}

	beforeStr := normalizeNewlines(string(origBytes))
	afterStr := normalizeNewlines(string(newBytes))
	changed := beforeStr != afterStr
	diff := ""
	if changed {
		diff = buildUnifiedDiff(filepath.Base(resolved), beforeStr, afterStr)
	}

	applied := false
	if !dryRun && changed {
		if err := atomicWriteFile(resolved, newBytes, info.Mode().Perm()); err != nil {
			return mcpkit.Error("write patched file: %v", err), nil, nil
		}
		applied = true
	}

	query := in.Query
	if query == "" && len(ops) == 1 {
		query = ops[0].Path
	} else if len(ops) > 1 {
		query = fmt.Sprintf("%d ops", len(ops))
	}
	out := structPatchOutput{
		File:     resolved,
		Format:   format,
		Query:    query,
		DryRun:   dryRun,
		Applied:  applied,
		Changed:  changed,
		Mode:     mode,
		Warnings: warnings,
		Hints:    hints,
		Diff:     diff,
	}
	if dryRun && changed {
		out.Hints = append(out.Hints, "preview only: call again with dry_run=false to write this change")
	}
	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

func opName(op patchOp) string {
	if op.Op == "" {
		return "set"
	}
	return strings.ToLower(op.Op)
}

// expectedPatchedDoc applies the change to the decoded document.
func expectedPatchedDoc(orig []byte, format string, tokens []pathToken, val any, isDelete bool) (any, bool, error) {
	doc, err := parseStructured(orig, format)
	if err != nil {
		return nil, false, fmt.Errorf("parse %s: %v", format, err)
	}
	if doc == nil {
		doc = make(map[string]any)
	}
	if isDelete {
		updated, deleted, err := deleteQuery(doc, tokens)
		if err != nil {
			return nil, false, fmt.Errorf("delete: %v", err)
		}
		return updated, deleted, nil
	}
	updated, err := setQuery(doc, tokens, val)
	if err != nil {
		return nil, false, fmt.Errorf("set: %v", err)
	}
	return updated, true, nil
}

func semanticallyEqual(data []byte, format string, expected any) (bool, error) {
	got, err := parseStructured(data, format)
	if err != nil {
		return false, err
	}
	return reflect.DeepEqual(normalizeValue(got), normalizeValue(expected)), nil
}

func detectStructFormat(path, explicit string, allowEnv bool) (string, error) {
	f := strings.ToLower(strings.TrimSpace(explicit))
	if f != "" {
		switch f {
		case "json", "jsonc", "toml":
			if f == "jsonc" {
				return "json", nil
			}
			return f, nil
		case "yaml", "yml":
			return "yaml", nil
		case "env":
			if !allowEnv {
				return "", fmt.Errorf("format %q is not supported by struct_patch (supported: json, yaml, toml)", f)
			}
			return "env", nil
		default:
			if allowEnv {
				return "", fmt.Errorf("unsupported format %q (supported: json, yaml, toml, env)", explicit)
			}
			return "", fmt.Errorf("unsupported format %q (supported: json, yaml, toml)", explicit)
		}
	}

	base := strings.ToLower(filepath.Base(path))
	ext := strings.ToLower(filepath.Ext(base))
	switch ext {
	case ".json", ".jsonc", ".code-workspace":
		return "json", nil
	case ".yaml", ".yml":
		return "yaml", nil
	case ".toml":
		return "toml", nil
	}
	if base == ".env" || strings.HasPrefix(base, ".env.") || ext == ".env" {
		if !allowEnv {
			return "", fmt.Errorf(".env format is not supported by struct_patch (supported: json, yaml, toml)")
		}
		return "env", nil
	}

	if allowEnv {
		return "", fmt.Errorf("cannot detect format for %q; specify format (json, yaml, toml, env)", filepath.Base(path))
	}
	return "", fmt.Errorf("cannot detect format for %q; specify format (json, yaml, toml)", filepath.Base(path))
}

func parseStructured(data []byte, format string) (any, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})

	switch format {
	case "json":
		if len(bytes.TrimSpace(data)) == 0 {
			return nil, fmt.Errorf("empty JSON document")
		}
		// JSONC (comments, trailing commas) is accepted for every JSON file:
		// tsconfig.json, VS Code settings and similar files rely on it.
		v, err := decodeJSONC(data)
		if err != nil {
			return nil, err
		}
		return normalizeValue(v), nil

	case "yaml":
		var v any
		if err := yaml.Unmarshal(data, &v); err != nil {
			return nil, err
		}
		return normalizeValue(v), nil

	case "toml":
		var v any
		if err := toml.Unmarshal(data, &v); err != nil {
			return nil, err
		}
		return normalizeValue(v), nil

	case "env":
		return parseEnvFile(string(data)), nil

	default:
		return nil, fmt.Errorf("unsupported format %q", format)
	}
}

func serializeStructured(doc any, format string) ([]byte, error) {
	switch format {
	case "json":
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err := enc.Encode(doc); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil

	case "yaml":
		var buf bytes.Buffer
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(doc); err != nil {
			_ = enc.Close()
			return nil, err
		}
		if err := enc.Close(); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil

	case "toml":
		return toml.Marshal(doc)

	default:
		return nil, fmt.Errorf("serialization not supported for format %q", format)
	}
}

func normalizeValue(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	case float64:
		if !math.IsNaN(x) && !math.IsInf(x, 0) && math.Trunc(x) == x && math.Abs(x) <= (1<<53) {
			return int64(x)
		}
		return x
	case int:
		return int64(x)
	case int32:
		return int64(x)
	case uint64:
		if x <= math.MaxInt64 {
			return int64(x)
		}
		return x
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = normalizeValue(val)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[fmt.Sprint(k)] = normalizeValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = normalizeValue(item)
		}
		return out
	default:
		return v
	}
}

func parseEnvFile(content string) map[string]any {
	res := make(map[string]any)
	lines := strings.Split(normalizeNewlines(content), "\n")
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
			line = strings.TrimSpace(line[len("export"):])
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		if key == "" {
			continue
		}
		res[key] = parseEnvValue(val)
	}
	return res
}

func parseEnvValue(raw string) string {
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		var b strings.Builder
		for i := 1; i < len(raw); i++ {
			if raw[i] == '\\' && i+1 < len(raw) {
				i++
				switch raw[i] {
				case 'n':
					b.WriteByte('\n')
				case 'r':
					b.WriteByte('\r')
				case 't':
					b.WriteByte('\t')
				case '"':
					b.WriteByte('"')
				case '\\':
					b.WriteByte('\\')
				default:
					b.WriteByte('\\')
					b.WriteByte(raw[i])
				}
				continue
			}
			if raw[i] == '"' {
				break
			}
			b.WriteByte(raw[i])
		}
		return b.String()
	}
	if raw[0] == '\'' {
		if end := strings.IndexByte(raw[1:], '\''); end >= 0 {
			return raw[1 : 1+end]
		}
		return raw[1:]
	}
	// Unquoted value: strip inline comment preceded by whitespace.
	for i := 1; i < len(raw); i++ {
		if raw[i] == '#' && (raw[i-1] == ' ' || raw[i-1] == '\t') {
			return strings.TrimSpace(raw[:i])
		}
	}
	return raw
}

func atomicWriteFile(target string, data []byte, perm os.FileMode) error {
	return fsutil.AtomicWrite(target, data, perm)
}

func normalizeNewlines(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func buildUnifiedDiff(name, before, after string) string {
	return textdiff.Unified(name, before, after)
}
