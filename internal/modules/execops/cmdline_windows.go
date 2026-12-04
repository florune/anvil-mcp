//go:build windows

package execops

import (
	"os/exec"
	"syscall"
)

// setRawCmdLine passes an exact command line to CreateProcess; cmd.exe has its
// own quoting rules that Go's argv escaping does not follow.
func setRawCmdLine(cmd *exec.Cmd, line string) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CmdLine = line
}
