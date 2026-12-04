//go:build !windows

package winops

import (
	"context"
	"errors"
)

func inspectPorts(_ context.Context, _ int, _ string, _ int) (*portInspectOutput, error) {
	return nil, errors.New("port_inspect is only supported on Windows")
}
