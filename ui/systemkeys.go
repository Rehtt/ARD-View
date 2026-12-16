package ui

import (
	"github.com/Rehtt/ard-view/internal/winhook"
	"github.com/egoist/mygo"
)

var setNativeFullscreen func(bool)

// SetSessionWindow 绑定会话所在的原生窗口，供全屏切换和系统键转发使用。
func SetSessionWindow(w *mygo.Window) {
	SetWindowHandle(w.NativeHandle)
	setNativeFullscreen = w.SetFullScreen
}

// SetWindowHandle 注入取得本窗口原生句柄（Windows 上是 HWND）的函数，用于判断本窗口是否在前台。
func SetWindowHandle(f func() uintptr) { setWindowHandle(f) }

// 下面两个变量让测试可以替换钩子和前台判断。
var (
	installSystemKeys   func(onKey func(winhook.Event) (uint16, bool)) (func(), error) = winhook.Install
	ourWindowForeground                                                                = ourWindowForegroundOS
)
