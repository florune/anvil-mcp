//go:build !windows

package winops

func ansiCodePage() int { return 0 }

func windowsVersion() string { return "" }
