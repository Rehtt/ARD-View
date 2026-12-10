//go:build windows

package winhook

import (
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	whKeyboardLL = 13

	wmKeyDown    = 0x0100
	wmKeyUp      = 0x0101
	wmSysKeyDown = 0x0104
	wmSysKeyUp   = 0x0105

	llkhfExtended = 0x01
	llkhfInjected = 0x10
	llkhfAltDown  = 0x20

	vkShift   = 0x10
	vkControl = 0x11
	vkMenu    = 0x12
)

var (
	user32                  = syscall.NewLazyDLL("user32.dll")
	procSetWindowsHookExW   = user32.NewProc("SetWindowsHookExW")
	procCallNextHookEx      = user32.NewProc("CallNextHookEx")
	procUnhookWindowsHookEx = user32.NewProc("UnhookWindowsHookEx")
	procGetAsyncKeyState    = user32.NewProc("GetAsyncKeyState")
)

// kbdLLHookStruct 对应 Win32 的 KBDLLHOOKSTRUCT。
type kbdLLHookStruct struct {
	vkCode      uint32
	scanCode    uint32
	flags       uint32
	time        uint32
	dwExtraInfo uintptr
}

// 同一时刻只有一个钩子；回调只在安装它的线程（拥有消息循环的主线程）上运行。
var (
	hookHandle uintptr
	handler    func(Event) (uint16, bool)
)

func callNext(nCode int32, wParam, lParam uintptr) uintptr {
	r, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
	return r
}

// keyHeld 用 GetAsyncKeyState 查修饰键当前是否按住。
func keyHeld(vk uintptr) bool {
	r, _, _ := procGetAsyncKeyState.Call(vk)
	return r&0x8000 != 0
}

func proc(nCode int32, wParam, lParam uintptr) (ret uintptr) {
	// Go 的 panic 不能越过 Windows 回调，出错一律放行。
	defer func() {
		if recover() != nil {
			ret = callNext(nCode, wParam, lParam)
		}
	}()
	if nCode < 0 || handler == nil {
		return callNext(nCode, wParam, lParam)
	}
	var down bool
	switch wParam {
	case wmKeyDown, wmSysKeyDown:
		down = true
	case wmKeyUp, wmSysKeyUp:
	default:
		return callNext(nCode, wParam, lParam)
	}
	// lParam 是系统传入的 KBDLLHOOKSTRUCT 指针，只在回调期间有效。
	k := *(**kbdLLHookStruct)(unsafe.Pointer(&lParam))
	// 修饰键状态：Alt 取事件自带的 LLKHF_ALTDOWN 或 GetAsyncKeyState，
	// Ctrl 和 Shift 用 GetAsyncKeyState（不在 Go 侧自己跟踪，钩子装上之前按住的键也能算对）。
	ev := Event{
		VK:       k.vkCode,
		Down:     down,
		Alt:      k.flags&llkhfAltDown != 0 || keyHeld(vkMenu),
		Ctl:      keyHeld(vkControl),
		Shift:    keyHeld(vkShift),
		Ext:      k.flags&llkhfExtended != 0,
		Injected: k.flags&llkhfInjected != 0,
	}
	if _, swallow := handler(ev); swallow {
		return 1
	}
	return callNext(nCode, wParam, lParam)
}

// Install 在调用线程上安装低级键盘钩子，调用线程必须有消息循环。
// onKey 在钩子回调里同步调用，必须极快，不得阻塞；返回 swallow 为真时按键不再交给 Windows。
func Install(onKey func(Event) (usage uint16, swallow bool)) (uninstall func(), err error) {
	if hookHandle != 0 {
		return nil, errors.New("winhook: 已安装")
	}
	cb := windows.NewCallback(proc)
	h, _, e := procSetWindowsHookExW.Call(whKeyboardLL, cb, 0, 0)
	if h == 0 {
		return nil, e
	}
	hookHandle = h
	handler = onKey
	return func() {
		if hookHandle != 0 {
			procUnhookWindowsHookEx.Call(hookHandle)
			hookHandle = 0
			handler = nil
		}
	}, nil
}
