//go:build windows

package ui

import "syscall"

var procGetDpiForWindow = syscall.NewLazyDLL("user32.dll").NewProc("GetDpiForWindow")

// windowDPIScaleOS 返回 GetDpiForWindow(hwnd)/96；取不到句柄或 API 时返回 1。只在主线程调用。
func windowDPIScaleOS() float64 {
	if hwnd == 0 && windowHandle != nil {
		hwnd = windowHandle()
	}
	if hwnd == 0 || procGetDpiForWindow.Find() != nil {
		return 1
	}
	dpi, _, _ := procGetDpiForWindow.Call(hwnd)
	if dpi == 0 {
		return 1
	}
	return float64(dpi) / 96
}
