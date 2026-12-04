//go:build windows

package fsutil

import (
	"fmt"
	"syscall"
	"unsafe"
)

type shFileOpStruct struct {
	Hwnd                 uintptr
	Func                 uint32
	From                 *uint16
	To                   *uint16
	Flags                uint16
	AnyOperationsAborted int32
	NameMappings         uintptr
	ProgressTitle        *uint16
}

const (
	foDelete          = 0x3
	fofSilent         = 0x4
	fofNoConfirmation = 0x10
	fofAllowUndo      = 0x40
	fofNoErrorUI      = 0x400
)

var procSHFileOperationW = syscall.NewLazyDLL("shell32.dll").NewProc("SHFileOperationW")

// TrashSupported reports whether MoveToTrash can use the Recycle Bin.
func TrashSupported() bool { return true }

// MoveToTrash sends a file or directory to the Windows Recycle Bin.
func MoveToTrash(path string) error {
	// pFrom must be double-NUL terminated.
	u, err := syscall.UTF16FromString(path)
	if err != nil {
		return err
	}
	u = append(u, 0)
	op := shFileOpStruct{
		Func:  foDelete,
		From:  &u[0],
		Flags: fofAllowUndo | fofNoConfirmation | fofSilent | fofNoErrorUI,
	}
	r, _, _ := procSHFileOperationW.Call(uintptr(unsafe.Pointer(&op)))
	if r != 0 {
		return fmt.Errorf("SHFileOperation failed with code 0x%x", r)
	}
	if op.AnyOperationsAborted != 0 {
		return fmt.Errorf("moving to the Recycle Bin was aborted")
	}
	return nil
}
