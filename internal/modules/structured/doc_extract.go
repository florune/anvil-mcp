package structured

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/florune/anvil-mcp/internal/mcpkit"

	"github.com/dslipak/pdf"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultPDFMaxPages   = 20
	maxPDFPagesCap       = 100
	maxDocxDecompressCap = 20 * 1024 * 1024
)

type docExtractInput struct {
	Path     string `json:"path" jsonschema:"Path to .docx, .pdf, or .zip file inside allowed roots"`
	Entry    string `json:"entry,omitempty" jsonschema:"For .zip files, specific archive member path to preview as text"`
	MaxPages int    `json:"max_pages,omitempty" jsonschema:"For .pdf files, maximum pages to extract (default 20, max 100)"`
	MaxBytes int    `json:"max_bytes,omitempty" jsonschema:"Maximum text bytes to return (default from config)"`
}

type zipEntryInfo struct {
	Name              string `json:"name"`
	IsDir             bool   `json:"is_dir,omitempty"`
	CompressedBytes   uint64 `json:"compressed_bytes"`
	UncompressedBytes uint64 `json:"uncompressed_bytes"`
	ModTime           string `json:"mod_time,omitempty"`
}

type docExtractOutput struct {
	File              string         `json:"file"`
	Format            string         `json:"format"`
	Entry             string         `json:"entry,omitempty"`
	TotalPages        int            `json:"total_pages,omitempty"`
	PagesExtracted    int            `json:"pages_extracted,omitempty"`
	TotalEntries      int            `json:"total_entries,omitempty"`
	UncompressedBytes uint64         `json:"uncompressed_bytes,omitempty"`
	Truncated         bool           `json:"truncated"`
	Entries           []zipEntryInfo `json:"entries,omitempty"`
	Content           string         `json:"content,omitempty"`
}

func (m *Module) registerDocExtract(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "doc_extract",
		Description: "Extract readable text from Word (.docx) and PDF (.pdf) documents, or list/preview entries inside ZIP (.zip) archives " +
			"in pure Go with strict decompression caps and panic protection. Avoids shelling out to Python/PowerShell document scripts.",
		Annotations: &mcp.ToolAnnotations{
			Title:           "Extract Document or Archive",
			ReadOnlyHint:    true,
			DestructiveHint: mcpkit.BoolPtr(false),
			IdempotentHint:  true,
			OpenWorldHint:   mcpkit.BoolPtr(false),
		},
	}, m.handleDocExtract)
}

func (m *Module) handleDocExtract(ctx context.Context, _ *mcp.CallToolRequest, in docExtractInput) (*mcp.CallToolResult, any, error) {
	resolved, err := m.guard.ResolveExisting(in.Path)
	if err != nil {
		return mcpkit.Error("invalid path: %v", err), nil, nil
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return mcpkit.Error("stat file: %v", err), nil, nil
	}
	if info.IsDir() {
		return mcpkit.Error("path %q is a directory, expected .docx, .pdf, or .zip file", in.Path), nil, nil
	}
	if info.Size() > m.maxFileBytes() {
		return mcpkit.Error("file %q (%d bytes) exceeds max_file_bytes limit (%d bytes)", filepath.Base(resolved), info.Size(), m.maxFileBytes()), nil, nil
	}

	maxBytes := in.MaxBytes
	if maxBytes <= 0 {
		maxBytes = m.cfg.MaxDocBytes
	}
	if maxBytes <= 0 {
		maxBytes = 49152
	}
	if maxBytes > m.maxOutputBytes() {
		maxBytes = m.maxOutputBytes()
	}

	ext := strings.ToLower(filepath.Ext(resolved))
	var out *docExtractOutput
	switch ext {
	case ".docx":
		out, err = m.extractDocx(resolved, maxBytes)
	case ".pdf":
		maxPages := in.MaxPages
		if maxPages <= 0 {
			maxPages = defaultPDFMaxPages
		}
		if maxPages > maxPDFPagesCap {
			maxPages = maxPDFPagesCap
		}
		out, err = extractPDFSafe(ctx, resolved, info.Size(), maxPages, maxBytes)
	case ".zip":
		out, err = m.extractZip(resolved, in.Entry, maxBytes)
	default:
		return mcpkit.Error("unsupported document format %q (supported: .docx, .pdf, .zip)", ext), nil, nil
	}
	if err != nil {
		return mcpkit.Error("extract %q: %v", filepath.Base(resolved), err), nil, nil
	}

	return mcpkit.JSON(out, m.maxOutputBytes()), nil, nil
}

// --- DOCX Extractor ---

func (m *Module) extractDocx(path string, maxBytes int) (*docExtractOutput, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("open docx archive: %w", err)
	}
	defer zr.Close()

	var docFile *zip.File
	for _, f := range zr.File {
		if strings.EqualFold(f.Name, "word/document.xml") {
			docFile = f
			break
		}
	}
	if docFile == nil {
		return nil, errors.New("word/document.xml not found in .docx archive")
	}

	maxXMLBytes := m.maxFileBytes()
	if maxXMLBytes > maxDocxDecompressCap {
		maxXMLBytes = maxDocxDecompressCap
	}

	rc, err := docFile.Open()
	if err != nil {
		return nil, fmt.Errorf("open word/document.xml: %w", err)
	}
	defer rc.Close()

	xmlBytes, err := io.ReadAll(io.LimitReader(rc, maxXMLBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read word/document.xml: %w", err)
	}
	if int64(len(xmlBytes)) > maxXMLBytes {
		return nil, fmt.Errorf("decompressed word/document.xml exceeds safety limit (%d bytes)", maxXMLBytes)
	}

	text, err := parseDocxXML(xmlBytes)
	if err != nil {
		return nil, fmt.Errorf("parse word/document.xml: %w", err)
	}

	truncated := false
	if len(text) > maxBytes {
		text = mcpkit.TruncateEllipsis(text, maxBytes)
		truncated = true
	}

	return &docExtractOutput{
		File:      path,
		Format:    "docx",
		Truncated: truncated,
		Content:   text,
	}, nil
}

func parseDocxXML(data []byte) (string, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))

	var (
		blocks   []string
		inTable  int
		inRow    bool
		inCell   bool
		inPara   bool
		inText   bool
		rowCells []string
		cellBuf  []string
		paraBuf  strings.Builder
	)

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}

		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "tbl":
				inTable++
			case "tr":
				if inTable > 0 {
					inRow = true
					rowCells = rowCells[:0]
				}
			case "tc":
				if inRow {
					inCell = true
					cellBuf = cellBuf[:0]
				}
			case "p":
				inPara = true
				paraBuf.Reset()
			case "t":
				if inPara {
					inText = true
				}
			case "tab":
				if inPara {
					paraBuf.WriteByte('\t')
				}
			case "br", "cr":
				if inPara {
					paraBuf.WriteByte('\n')
				}
			}

		case xml.CharData:
			if inText {
				paraBuf.Write(t)
			}

		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				if inPara {
					line := strings.TrimSpace(paraBuf.String())
					if inCell {
						if line != "" {
							cellBuf = append(cellBuf, line)
						}
					} else if line != "" {
						blocks = append(blocks, line)
					}
					inPara = false
					paraBuf.Reset()
				}
			case "tc":
				if inCell {
					rowCells = append(rowCells, strings.Join(cellBuf, " "))
					inCell = false
				}
			case "tr":
				if inRow {
					if len(rowCells) > 0 {
						blocks = append(blocks, "| "+strings.Join(rowCells, " | ")+" |")
					}
					inRow = false
				}
			case "tbl":
				if inTable > 0 {
					inTable--
				}
			}
		}
	}

	return strings.Join(blocks, "\n"), nil
}

// --- PDF Extractor (with panic recovery) ---

func extractPDFSafe(ctx context.Context, filePath string, size int64, maxPages, maxBytes int) (out *docExtractOutput, err error) {
	defer func() {
		if r := recover(); r != nil {
			out = nil
			err = fmt.Errorf("malformed PDF caused parser panic: %v", r)
		}
	}()

	f, openErr := os.Open(filePath)
	if openErr != nil {
		return nil, openErr
	}
	defer f.Close()

	reader, readErr := pdf.NewReader(f, size)
	if readErr != nil {
		return nil, fmt.Errorf("parse pdf: %w", readErr)
	}

	totalPages := reader.NumPage()
	if totalPages <= 0 {
		return &docExtractOutput{
			File:           filePath,
			Format:         "pdf",
			TotalPages:     0,
			PagesExtracted: 0,
			Truncated:      false,
			Content:        "",
		}, nil
	}

	limitPages := totalPages
	truncated := false
	if limitPages > maxPages {
		limitPages = maxPages
		truncated = true
	}

	var (
		buf            strings.Builder
		pagesExtracted int
	)

	for pageNum := 1; pageNum <= limitPages; pageNum++ {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		page := reader.Page(pageNum)
		if page.V.IsNull() {
			continue
		}
		text, pageErr := page.GetPlainText(nil)
		if pageErr != nil {
			return nil, fmt.Errorf("extract page %d: %w", pageNum, pageErr)
		}
		pagesExtracted++
		if totalPages > 1 {
			if buf.Len() > 0 {
				buf.WriteString("\n\n")
			}
			fmt.Fprintf(&buf, "--- Page %d ---\n", pageNum)
		}
		buf.WriteString(strings.TrimSpace(text))
		if buf.Len() > maxBytes {
			truncated = true
			break
		}
	}

	content := buf.String()
	if len(content) > maxBytes {
		content = mcpkit.TruncateEllipsis(content, maxBytes)
		truncated = true
	}

	return &docExtractOutput{
		File:           filePath,
		Format:         "pdf",
		TotalPages:     totalPages,
		PagesExtracted: pagesExtracted,
		Truncated:      truncated,
		Content:        content,
	}, nil
}

// --- ZIP Lister & Member Extractor ---

func (m *Module) extractZip(filePath, entryReq string, maxBytes int) (*docExtractOutput, error) {
	zr, err := zip.OpenReader(filePath)
	if err != nil {
		return nil, fmt.Errorf("open zip archive: %w", err)
	}
	defer zr.Close()

	entryTrim := strings.TrimSpace(entryReq)
	if entryTrim == "" {
		maxEntries := m.cfg.MaxZipEntries
		if maxEntries <= 0 {
			maxEntries = 200
		}
		total := len(zr.File)
		limit := total
		truncated := false
		if limit > maxEntries {
			limit = maxEntries
			truncated = true
		}
		entries := make([]zipEntryInfo, 0, limit)
		for i := 0; i < limit; i++ {
			f := zr.File[i]
			mod := ""
			if !f.Modified.IsZero() {
				mod = f.Modified.UTC().Format(time.RFC3339)
			}
			entries = append(entries, zipEntryInfo{
				Name:              f.Name,
				IsDir:             f.FileInfo().IsDir(),
				CompressedBytes:   f.CompressedSize64,
				UncompressedBytes: f.UncompressedSize64,
				ModTime:           mod,
			})
		}
		return &docExtractOutput{
			File:         filePath,
			Format:       "zip",
			TotalEntries: total,
			Truncated:    truncated,
			Entries:      entries,
		}, nil
	}

	cleanEntry, err := validateZipEntryPath(entryTrim)
	if err != nil {
		return nil, err
	}

	var matched *zip.File
	for _, f := range zr.File {
		norm := strings.TrimPrefix(path.Clean(strings.ReplaceAll(f.Name, "\\", "/")), "./")
		if norm == cleanEntry {
			matched = f
			break
		}
	}
	if matched == nil {
		return nil, fmt.Errorf("zip entry %q not found", entryTrim)
	}
	if matched.FileInfo().IsDir() {
		return nil, fmt.Errorf("zip entry %q is a directory", entryTrim)
	}

	rc, err := matched.Open()
	if err != nil {
		return nil, fmt.Errorf("open zip entry %q: %w", entryTrim, err)
	}
	defer rc.Close()

	// Strictly cap decompressed bytes read (anti-Zip-Bomb protection).
	data, err := io.ReadAll(io.LimitReader(rc, int64(maxBytes)+1))
	if err != nil {
		return nil, fmt.Errorf("read zip entry %q: %w", entryTrim, err)
	}
	if isBinaryContent(data) {
		return nil, fmt.Errorf("zip entry %q appears to be binary and cannot be previewed as text", entryTrim)
	}

	truncated := false
	content := string(data)
	if len(data) > maxBytes {
		content = mcpkit.TruncateEllipsis(content, maxBytes)
		truncated = true
	}

	return &docExtractOutput{
		File:              filePath,
		Format:            "zip",
		Entry:             matched.Name,
		UncompressedBytes: matched.UncompressedSize64,
		Truncated:         truncated,
		Content:           content,
	}, nil
}

func validateZipEntryPath(entry string) (string, error) {
	if strings.ContainsRune(entry, '\x00') {
		return "", errors.New("zip entry must not contain NUL bytes")
	}
	slashed := strings.ReplaceAll(entry, "\\", "/")
	if strings.HasPrefix(slashed, "/") {
		return "", fmt.Errorf("zip entry %q must be a relative path", entry)
	}
	if len(slashed) >= 2 && slashed[1] == ':' {
		return "", fmt.Errorf("zip entry %q must not contain a drive prefix", entry)
	}
	for _, seg := range strings.Split(slashed, "/") {
		if seg == ".." {
			return "", fmt.Errorf("zip entry %q must not contain '..' traversal segments", entry)
		}
	}
	cleaned := path.Clean(slashed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("invalid zip entry path %q", entry)
	}
	return cleaned, nil
}
