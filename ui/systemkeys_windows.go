//go:build windows

package ui

import "syscall"

var procGetForegroundWindow = syscall.NewLazyDLL("user32.dll").NewProc("GetForegroundWindow")

func ourWindowForegroundOS(hwnd uintptr) bool {
	fg, _, _ := procGetForegroundWindow.Call()
	return hwnd != 0 && fg == hwnd
}
