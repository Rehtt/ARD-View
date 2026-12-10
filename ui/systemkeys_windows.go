//go:build windows

package ui

import "syscall"

var procGetForegroundWindow = syscall.NewLazyDLL("user32.dll").NewProc("GetForegroundWindow")

var windowHandle func() uintptr

func setWindowHandle(f func() uintptr) { windowHandle = f }

// hwnd 缓存本窗口句柄；窗口创建后不变，只在主线程上读写。
var hwnd uintptr

// ourWindowForegroundOS 报告前台窗口是不是本窗口。
func ourWindowForegroundOS() bool {
	if hwnd == 0 && windowHandle != nil {
		hwnd = windowHandle()
	}
	if hwnd == 0 {
		return false
	}
	fg, _, _ := procGetForegroundWindow.Call()
	return fg == hwnd
}
