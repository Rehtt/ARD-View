//go:build !windows

package ui

// ourWindowForegroundOS 在非 Windows 平台上没有钩子，恒为假。
func ourWindowForegroundOS() bool { return false }

func setWindowHandle(func() uintptr) {}
