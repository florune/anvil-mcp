//go:build !windows

package execops

import "os/exec"

// setRawCmdLine is only meaningful on Windows.
func setRawCmdLine(cmd *exec.Cmd, line string) {}
