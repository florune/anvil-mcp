//go:build windows

// Package procjob ties a process and all of its descendants together so they
// can be killed as a unit (Windows Job Objects), and starts processes without
// popping up console windows.
package procjob

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Job owns a set of processes; closing or killing it terminates all of them.
type Job struct {
	h windows.Handle
}

// New creates a job whose processes are killed when the job handle closes.
func New() (*Job, error) {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create job object: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	if _, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("configure job object: %w", err)
	}
	return &Job{h: h}, nil
}

// Prepare sets process attributes before Start: no console window and a new
// process group (so console control events do not hit the server).
func Prepare(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP
	cmd.SysProcAttr.HideWindow = true
}

// Assign adds a started process to the job. Children it spawns afterwards are
// included automatically.
func (j *Job) Assign(p *os.Process) error {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(p.Pid))
	if err != nil {
		return fmt.Errorf("open process: %w", err)
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(j.h, h); err != nil {
		return fmt.Errorf("assign process to job: %w", err)
	}
	return nil
}

// Kill terminates every process in the job.
func (j *Job) Kill() error {
	if j == nil || j.h == 0 {
		return nil
	}
	return windows.TerminateJobObject(j.h, 1)
}

// ActiveProcesses returns how many processes in the job are still running.
func (j *Job) ActiveProcesses() int {
	if j == nil || j.h == 0 {
		return 0
	}
	var info jobBasicAccounting
	if err := windows.QueryInformationJobObject(j.h, windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return 0
	}
	return int(info.ActiveProcesses)
}

// Leftover returns the number of processes still running in the job, ignoring
// conhost.exe (Windows attaches a hidden console host to console programs,
// which exits on its own). It waits briefly for processes that are exiting.
func (j *Job) Leftover(wait time.Duration) int {
	deadline := time.Now().Add(wait)
	for {
		n := 0
		for _, pid := range j.processIDs() {
			if !strings.EqualFold(processImageName(pid), "conhost.exe") {
				n++
			}
		}
		if n == 0 || time.Now().After(deadline) {
			return n
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (j *Job) processIDs() []uint32 {
	if j == nil || j.h == 0 {
		return nil
	}
	// JOBOBJECT_BASIC_PROCESS_ID_LIST: two DWORDs then ULONG_PTR ids.
	const maxIDs = 256
	buf := make([]uintptr, 2+maxIDs) // generous: header fits in the first entries
	if err := windows.QueryInformationJobObject(j.h, windows.JobObjectBasicProcessIdList,
		uintptr(unsafe.Pointer(&buf[0])), uint32(len(buf))*uint32(unsafe.Sizeof(buf[0])), nil); err != nil {
		return nil
	}
	hdr := (*[2]uint32)(unsafe.Pointer(&buf[0]))
	count := int(hdr[1]) // NumberOfProcessIdsInList
	ids := unsafe.Slice((*uintptr)(unsafe.Add(unsafe.Pointer(&buf[0]), 8)), maxIDs)
	out := make([]uint32, 0, count)
	for i := 0; i < count && i < maxIDs; i++ {
		out = append(out, uint32(ids[i]))
	}
	return out
}

func processImageName(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return filepath.Base(windows.UTF16ToString(buf[:size]))
}

// Close releases the job; because of KILL_ON_JOB_CLOSE, remaining processes die.
func (j *Job) Close() error {
	if j == nil || j.h == 0 {
		return nil
	}
	err := windows.CloseHandle(j.h)
	j.h = 0
	return err
}

// jobBasicAccounting mirrors JOBOBJECT_BASIC_ACCOUNTING_INFORMATION.
type jobBasicAccounting struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}
