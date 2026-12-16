package ui

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type sessionWindow interface {
	IsMinimized() bool
	Restore()
	Focus()
	Close()
	SetFullScreen(bool)
	SetTitle(string)
	NativeHandle() uintptr
}

type mainWindow interface {
	OnClose(func(*mygo.CloseEvent)) func()
	Close()
}

type openSessionWindow func(title string, mount func(sessionWindow), closed func()) sessionWindow

func openNativeSession(title string, mount func(sessionWindow), closed func()) sessionWindow {
	var w *mygo.Window
	w = mygo.NewWindow(mygo.WindowOptions{Title: title, Width: 960, Height: 640, Content: ui.View(func() { mount(w) })})
	w.OnClosed(closed)
	return w
}

type connectionEntry struct {
	window  sessionWindow
	session *activeSession
	// 已拨通但原生视图尚未挂载时，由这里持有连接和解码器。
	release   func()
	transfer  bool
	showFiles bool
}

func (e *connectionEntry) activate(files bool) {
	if files {
		e.showFiles = true
	}
	if e.window == nil {
		return
	}
	if e.window.IsMinimized() {
		e.window.Restore()
	}
	e.window.Focus()
	if e.showFiles && e.session != nil {
		e.session.fileTransferOpen.Set(true)
		e.showFiles = false
	}
}
