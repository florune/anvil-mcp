//go:build windows

package winops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/florune/anvil-mcp/internal/mcpkit"
)

const psClipboardInfoScript = `
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
$hasText = [System.Windows.Forms.Clipboard]::ContainsText()
$textLen = 0
if ($hasText) {
  $t = [System.Windows.Forms.Clipboard]::GetText()
  if ($null -ne $t) { $textLen = $t.Length }
}
$hasImage = [System.Windows.Forms.Clipboard]::ContainsImage()
$imgW = 0
$imgH = 0
if ($hasImage) {
  $img = [System.Windows.Forms.Clipboard]::GetImage()
  if ($null -ne $img) {
    try {
      $imgW = $img.Width
      $imgH = $img.Height
    } finally {
      $img.Dispose()
    }
  }
}
$hasFiles = [System.Windows.Forms.Clipboard]::ContainsFileDropList()
$fileCount = 0
if ($hasFiles) {
  $files = [System.Windows.Forms.Clipboard]::GetFileDropList()
  if ($null -ne $files) { $fileCount = $files.Count }
}
[PSCustomObject]@{
  has_text     = $hasText
  text_length  = $textLen
  has_image    = $hasImage
  image_width  = $imgW
  image_height = $imgH
  has_files    = $hasFiles
  file_count   = $fileCount
} | ConvertTo-Json -Compress
`

const psClipboardReadTextScript = `
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
Add-Type -AssemblyName System.Windows.Forms
$hasText = [System.Windows.Forms.Clipboard]::ContainsText()
$text = ''
if ($hasText) {
  $t = [System.Windows.Forms.Clipboard]::GetText()
  if ($null -ne $t) { $text = $t }
}
[PSCustomObject]@{
  has_text = $hasText
  length   = $text.Length
  text     = $text
} | ConvertTo-Json -Compress
`

const psClipboardSaveImageScript = `
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
$outPath = $env:ANVIL_CLIP_OUT
if ([string]::IsNullOrWhiteSpace($outPath)) {
  [PSCustomObject]@{ saved = $false; error = 'ANVIL_CLIP_OUT is empty' } | ConvertTo-Json -Compress
  exit 0
}
if (-not [System.Windows.Forms.Clipboard]::ContainsImage()) {
  [PSCustomObject]@{ saved = $false; error = 'clipboard does not contain an image' } | ConvertTo-Json -Compress
  exit 0
}
$img = [System.Windows.Forms.Clipboard]::GetImage()
if ($null -eq $img) {
  [PSCustomObject]@{ saved = $false; error = 'failed to read image from clipboard' } | ConvertTo-Json -Compress
  exit 0
}
try {
  $ext = [System.IO.Path]::GetExtension($outPath).ToLowerInvariant()
  switch ($ext) {
    '.png'  { $fmt = [System.Drawing.Imaging.ImageFormat]::Png }
    '.jpg'  { $fmt = [System.Drawing.Imaging.ImageFormat]::Jpeg }
    '.jpeg' { $fmt = [System.Drawing.Imaging.ImageFormat]::Jpeg }
    '.bmp'  { $fmt = [System.Drawing.Imaging.ImageFormat]::Bmp }
    default { throw "unsupported image format: $ext" }
  }
  $img.Save($outPath, $fmt)
  [PSCustomObject]@{
    saved  = $true
    width  = $img.Width
    height = $img.Height
  } | ConvertTo-Json -Compress
} finally {
  $img.Dispose()
}
`

func runPowerShellSTA(ctx context.Context, script string, extraEnv ...string) ([]byte, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, winCmdTimeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, "powershell.exe", "-NoProfile", "-NonInteractive", "-STA", "-Command", script)
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("powershell clipboard script failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return bytes.TrimSpace(bytes.TrimPrefix(stdout.Bytes(), []byte{0xEF, 0xBB, 0xBF})), nil
}

func clipboardInfo(ctx context.Context) (*clipboardInfoOutput, error) {
	raw, err := runPowerShellSTA(ctx, psClipboardInfoScript)
	if err != nil {
		return nil, err
	}
	var out clipboardInfoOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse clipboard info JSON: %w", err)
	}
	return &out, nil
}

func clipboardReadText(ctx context.Context, maxBytes int) (*clipboardTextOutput, error) {
	raw, err := runPowerShellSTA(ctx, psClipboardReadTextScript)
	if err != nil {
		return nil, err
	}
	var out clipboardTextOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parse clipboard text JSON: %w", err)
	}
	// Reserve overhead for JSON envelope so truncated text stays well within maxBytes.
	textBudget := maxBytes - 512
	if textBudget < 256 {
		textBudget = maxBytes
	}
	if len(out.Text) > textBudget {
		out.Text = mcpkit.TruncateEllipsis(out.Text, textBudget)
		out.Truncated = true
	}
	return &out, nil
}

func clipboardSaveImage(ctx context.Context, resolvedOut string) (*clipboardSaveOutput, error) {
	if err := os.MkdirAll(filepath.Dir(resolvedOut), 0o755); err != nil {
		return nil, fmt.Errorf("create output directory: %w", err)
	}

	raw, err := runPowerShellSTA(ctx, psClipboardSaveImageScript, "ANVIL_CLIP_OUT="+resolvedOut)
	if err != nil {
		return nil, err
	}

	var psRes struct {
		Saved  bool   `json:"saved"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(raw, &psRes); err != nil {
		return nil, fmt.Errorf("parse clipboard save JSON: %w", err)
	}
	if !psRes.Saved {
		if psRes.Error != "" {
			return nil, errors.New(psRes.Error)
		}
		return nil, errors.New("failed to save clipboard image")
	}

	info, err := os.Stat(resolvedOut)
	if err != nil {
		return nil, fmt.Errorf("stat saved image: %w", err)
	}
	return &clipboardSaveOutput{
		Saved:     true,
		Path:      resolvedOut,
		Width:     psRes.Width,
		Height:    psRes.Height,
		SizeBytes: info.Size(),
	}, nil
}
