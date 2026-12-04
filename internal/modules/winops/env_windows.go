//go:build windows

package winops

import (
	"fmt"

	"golang.org/x/sys/windows"
)

func ansiCodePage() int {
	return int(windows.GetACP())
}

func windowsVersion() string {
	maj, min, build := windows.RtlGetNtVersionNumbers()
	name := "Windows"
	if maj == 10 && build >= 22000 {
		name = "Windows 11"
	} else if maj == 10 {
		name = "Windows 10"
	}
	return fmt.Sprintf("%s (%d.%d.%d)", name, maj, min, build)
}
