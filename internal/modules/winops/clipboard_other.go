//go:build !windows

package winops

import (
	"context"
	"errors"
)

func clipboardInfo(_ context.Context) (*clipboardInfoOutput, error) {
	return nil, errors.New("clipboard_tool is only supported on Windows")
}

func clipboardReadText(_ context.Context, _ int) (*clipboardTextOutput, error) {
	return nil, errors.New("clipboard_tool is only supported on Windows")
}

func clipboardSaveImage(_ context.Context, _ string) (*clipboardSaveOutput, error) {
	return nil, errors.New("clipboard_tool is only supported on Windows")
}
