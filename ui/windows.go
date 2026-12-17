package ui

import (
	"context"

	"github.com/Rehtt/ard-view/ui/locales"
	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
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
	Show()
	Hide()
	IsMinimized() bool
	Restore()
	Focus()
	Close()
}

type openSessionWindow func(opts mygo.WindowOptions, mount func(sessionWindow), closed func()) sessionWindow

func openNativeSession(opts mygo.WindowOptions, mount func(sessionWindow), closed func()) sessionWindow {
	var w *mygo.Window
	opts.Content = ui.View(func() { mount(w) })
	w = mygo.NewWindow(opts)
	w.OnClosed(closed)
	return w
}

type dialResult struct {
	remote  Remote
	decoder videoDecoder
	err     error
}

func (r *dialResult) close() {
	if r.remote != nil {
		_ = r.remote.Close()
	}
	if r.decoder != nil {
		r.decoder.Close()
	}
}

func connectionStatus(title string, err error, closeWindow func()) {
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Padding(24), s.Gap(12)).Children(func() {
		ui.Text(title).Style(s.FontWeight(s.Bold))
		if err != nil {
			ui.Text(locales.ConnectionFailed(title+" · "+err.Error())).Style(s.TextColor(s.Palette.Danger), s.BreakAll(true))
			ui.Button(locales.Close).OnClick(closeWindow)
			return
		}
		ui.Spinner().Label(locales.Connecting())
		ui.Text(locales.ConnectingToDevice)
	})
}

type connectionEntry struct {
	window    sessionWindow
	session   *activeSession
	cancel    context.CancelFunc
	result    *ui.Signal[*dialResult] // 远程窗口订阅，挂载会话前由条目持有拨号结果。
	transfer  bool
	showFiles bool
}

func (e *connectionEntry) connected() bool {
	if e == nil || e.result == nil {
		return false
	}
	r := e.result.Peek()
	return r != nil && r.err == nil
}

func (e *connectionEntry) close() {
	if e.cancel != nil {
		e.cancel()
	}
	if e.session != nil {
		e.session.close()
	} else if e.result != nil {
		if r := e.result.Peek(); r != nil && r.err == nil {
			r.close()
		}
	}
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
