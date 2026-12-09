package structured

import (
	"bufio"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/florune/anvil-mcp/internal/mcpkit"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/xuri/excelize/v2"
)

const maxTableLimitCap = 500

type tableInspectInput struct {
	Path    string   `json:"path" jsonschema:"Path to .xlsx, .csv, or .tsv file inside allowed roots"`
	Sheet   string   `json:"sheet,omitempty" jsonschema:"Worksheet name for .xlsx files (defaults to active/first sheet)"`
	Search  string   `json:"search,omitempty" jsonschema:"Case-insensitive substring filter matching any cell in a data row"`
	Columns []string `json:"columns,omitempty" jsonschema:"Subset of column header names to include in returned rows"`
	Offset  int      `json:"offset,omitempty" jsonschema:"0-based offset into matching data rows (default 0)"`
	Limit   int      `json:"limit,omitempty" jsonschema:"Maximum data rows to return (default from config, max 500)"`
}

type tableInspectOutput struct {
	File         string              `json:"file"`
	Format       string              `json:"format"`
	Sheets       []string            `json:"sheets,omitempty"`
	ActiveSheet  string              `json:"active_sheet,omitempty"`
	Headers      []string            `json:"headers"`
	TotalRows    int                 `json:"total_rows"`
	MatchedRows  int                 `json:"matched_rows"`
	ReturnedRows int                 `json:"returned_rows"`
	Truncated    bool                `json:"truncated"`
	Rows         []map[string]string `json:"rows"`
}

func (m *Module) registerTableInspect(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "table_inspect",
		Description: "Inspect Excel (.xlsx), CSV (.csv), and TSV (.tsv) files directly without writing Python/pandas scripts. " +
			"Supports sheet selection, UTF-8 BOM handling, case-insensitive row search, column projection, and offset/limit pagination.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Inspect Spreadsheet/CSV Table",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleTableInspect)
}

func (m *Module) handleTableInspect(ctx context.Context, _ *mcp.CallToolRequest, in tableInspectInput) (*mcp.CallToolResult, any, error) {
	resolved, err := m.guard.ResolveExisting(in.Path)
	if err != nil {
		return mcpkit.Error("invalid path: %v", err), nil, nil
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return mcpkit.Error("stat file: %v", err), nil, nil
	}
	if info.IsDir() {
		return mcpkit.Error("path %q is a directory, expected .xlsx, .csv, or .tsv file", in.Path), nil, nil
	}
	if info.Size() > m.maxFileBytes() {
		return mcpkit.Error("file %q (%d bytes) exceeds max_file_bytes limit (%d bytes)", filepath.Base(resolved), info.Size(), m.maxFileBytes()), nil, nil
	}

	offset := in.Offset
	if offset < 0 {
		offset = 0
	}
	limit := in.Limit
	if limit <= 0 {
		limit = m.cfg.MaxTableRows
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > maxTableLimitCap {
		limit = maxTableLimitCap
	}

	ext := strings.ToLower(filepath.Ext(resolved))
	var out *tableInspectOutput
	switch ext {
	case ".xlsx":
		out, err = inspectXLSX(ctx, resolved, in.Sheet, in.Search, in.Columns, offset, limit)
	case ".csv":
		out, err = inspectDelimited(ctx, resolved, "csv", ',', in.Search, in.Columns, offset, limit)
	case ".tsv":
		out, err = inspectDelimited(ctx, resolved, "tsv", '\t', in.Search, in.Columns, offset, limit)
	default:
		return mcpkit.Error("unsupported table format %q (supported: .xlsx, .csv, .tsv)", ext), nil, nil
	}
	if err != nil {
		return mcpkit.Error("inspect table %q: %v", filepath.Base(resolved), err), nil, nil
	}

	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

type tableAccumulator struct {
	searchLower string
	columnsReq  []string
	offset      int
	limit       int

	headersInitialized bool
	allHeaders         []string
	selectedHeaders    []string
	selectedIndices    []int

	totalRows   int
	matchedRows int
	rows        []map[string]string
}

func newTableAccumulator(search string, columns []string, offset, limit int) *tableAccumulator {
	return &tableAccumulator{
		searchLower: strings.ToLower(strings.TrimSpace(search)),
		columnsReq:  columns,
		offset:      offset,
		limit:       limit,
		rows:        []map[string]string{},
	}
}

func (a *tableAccumulator) feedRow(cells []string) error {
	if !a.headersInitialized {
		a.allHeaders = normalizeHeaders(cells)
		selHeaders, selIndices, err := resolveSelectedColumns(a.allHeaders, a.columnsReq)
		if err != nil {
			return err
		}
		a.selectedHeaders = selHeaders
		a.selectedIndices = selIndices
		a.headersInitialized = true
		return nil
	}

	a.totalRows++
	if a.searchLower != "" && !rowMatchesSearch(cells, a.searchLower) {
		return nil
	}
	a.matchedRows++

	if a.matchedRows <= a.offset {
		return nil
	}
	if len(a.rows) >= a.limit {
		return nil
	}

	rowObj := make(map[string]string, len(a.selectedHeaders))
	for i, colIdx := range a.selectedIndices {
		val := ""
		if colIdx < len(cells) {
			val = cells[colIdx]
		}
		rowObj[a.selectedHeaders[i]] = val
	}
	a.rows = append(a.rows, rowObj)
	return nil
}

func (a *tableAccumulator) result(file, format string, sheets []string, activeSheet string) *tableInspectOutput {
	headers := a.selectedHeaders
	if headers == nil {
		headers = []string{}
	}
	returned := len(a.rows)
	truncated := a.offset+returned < a.matchedRows
	return &tableInspectOutput{
		File:         file,
		Format:       format,
		Sheets:       sheets,
		ActiveSheet:  activeSheet,
		Headers:      headers,
		TotalRows:    a.totalRows,
		MatchedRows:  a.matchedRows,
		ReturnedRows: returned,
		Truncated:    truncated,
		Rows:         a.rows,
	}
}

func inspectXLSX(ctx context.Context, path, sheetReq, search string, columns []string, offset, limit int) (*tableInspectOutput, error) {
	f, err := excelize.OpenFile(path)
	if err != nil {
		return nil, fmt.Errorf("open xlsx: %w", err)
	}
	defer f.Close()

	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return nil, errors.New("workbook contains no sheets")
	}

	activeSheet := strings.TrimSpace(sheetReq)
	if activeSheet == "" {
		activeIdx := f.GetActiveSheetIndex()
		if activeIdx >= 0 && activeIdx < len(sheets) {
			activeSheet = sheets[activeIdx]
		} else {
			activeSheet = sheets[0]
		}
	} else {
		found := false
		for _, s := range sheets {
			if s == activeSheet {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("sheet %q not found (available sheets: %s)", activeSheet, strings.Join(sheets, ", "))
		}
	}

	rowsIter, err := f.Rows(activeSheet)
	if err != nil {
		return nil, fmt.Errorf("open rows iterator for sheet %q: %w", activeSheet, err)
	}
	defer rowsIter.Close()

	acc := newTableAccumulator(search, columns, offset, limit)
	for rowsIter.Next() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cols, err := rowsIter.Columns()
		if err != nil {
			return nil, fmt.Errorf("read xlsx row: %w", err)
		}
		if err := acc.feedRow(cols); err != nil {
			return nil, err
		}
	}
	if err := rowsIter.Error(); err != nil {
		return nil, fmt.Errorf("iterate xlsx rows: %w", err)
	}

	return acc.result(path, "xlsx", sheets, activeSheet), nil
}

func inspectDelimited(ctx context.Context, path, format string, comma rune, search string, columns []string, offset, limit int) (*tableInspectOutput, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	br := bufio.NewReader(f)
	// Strip UTF-8 BOM if present (common in Windows Excel CSV exports).
	if peek, err := br.Peek(3); err == nil && len(peek) == 3 && peek[0] == 0xEF && peek[1] == 0xBB && peek[2] == 0xBF {
		_, _ = br.Discard(3)
	}

	reader := csv.NewReader(br)
	reader.Comma = comma
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true

	acc := newTableAccumulator(search, columns, offset, limit)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", format, err)
		}
		if err := acc.feedRow(record); err != nil {
			return nil, err
		}
	}

	return acc.result(path, format, nil, ""), nil
}

func normalizeHeaders(raw []string) []string {
	out := make([]string, len(raw))
	counts := make(map[string]int, len(raw))
	for i, h := range raw {
		name := strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF"))
		if name == "" {
			name = fmt.Sprintf("col_%d", i+1)
		}
		counts[name]++
		if counts[name] > 1 {
			candidate := fmt.Sprintf("%s_%d", name, counts[name])
			for counts[candidate] > 0 {
				counts[name]++
				candidate = fmt.Sprintf("%s_%d", name, counts[name])
			}
			counts[candidate]++
			name = candidate
		}
		out[i] = name
	}
	return out
}

func resolveSelectedColumns(headers, requested []string) ([]string, []int, error) {
	if len(requested) == 0 {
		indices := make([]int, len(headers))
		for i := range headers {
			indices[i] = i
		}
		return headers, indices, nil
	}

	exactIdx := make(map[string]int, len(headers))
	lowerIdx := make(map[string]int, len(headers))
	for i, h := range headers {
		exactIdx[h] = i
		low := strings.ToLower(h)
		if _, exists := lowerIdx[low]; !exists {
			lowerIdx[low] = i
		}
	}

	selHeaders := make([]string, 0, len(requested))
	selIndices := make([]int, 0, len(requested))
	var missing []string

	for _, req := range requested {
		reqTrim := strings.TrimSpace(req)
		if reqTrim == "" {
			continue
		}
		if idx, ok := exactIdx[reqTrim]; ok {
			selHeaders = append(selHeaders, headers[idx])
			selIndices = append(selIndices, idx)
			continue
		}
		if idx, ok := lowerIdx[strings.ToLower(reqTrim)]; ok {
			selHeaders = append(selHeaders, headers[idx])
			selIndices = append(selIndices, idx)
			continue
		}
		missing = append(missing, reqTrim)
	}

	if len(missing) > 0 {
		return nil, nil, fmt.Errorf("unknown column(s) %v (available headers: %v)", missing, headers)
	}
	if len(selHeaders) == 0 {
		return nil, nil, errors.New("columns filter contained no valid column names")
	}
	return selHeaders, selIndices, nil
}

func rowMatchesSearch(cells []string, needleLower string) bool {
	for _, cell := range cells {
		if strings.Contains(strings.ToLower(cell), needleLower) {
			return true
		}
	}
	return false
}
