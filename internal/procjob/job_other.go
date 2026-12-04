//go:build !windows

package procjob

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

// Job approximates a Windows job object with a Unix process group.
type Job struct {
	pgid int
}

// New creates a job.
func New() (*Job, error) { return &Job{}, nil }

// Prepare starts the process in its own process group.
func Prepare(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// Assign records the process group of p.
func (j *Job) Assign(p *os.Process) error {
	j.pgid = p.Pid
	return nil
}

// Kill terminates the whole process group.
func (j *Job) Kill() error {
	if j == nil || j.pgid == 0 {
		return nil
	}
	return syscall.Kill(-j.pgid, syscall.SIGKILL)
}

// Leftover is not tracked on this platform.
func (j *Job) Leftover(wait time.Duration) int { return 0 }

// ActiveProcesses is not tracked on this platform.
func (j *Job) ActiveProcesses() int { return 0 }

// Close kills remaining processes in the group.
func (j *Job) Close() error {
	_ = j.Kill()
	return nil
}
