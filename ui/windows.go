package ui

import (
	"context"
	"errors"

	"github.com/Rehtt/ard-view/internal/auth/rsa1"
	"github.com/Rehtt/ard-view/internal/profiles"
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

const (
	windowFixed     = "fixed"
	windowRemember  = "remember"
	windowMaximized = "maximized"
)

func validWindowSize(width, height int) bool {
	return width >= 320 && height >= 240 && width <= 16384 && height <= 16384
}

func windowSizeMode(p profiles.Profile) string {
	switch p.WindowSize {
	case windowFixed, windowMaximized:
		return p.WindowSize
	case "":
		// 旧版固定大小只保存宽高，没有写入模式。
		if validWindowSize(p.WindowWidth, p.WindowHeight) {
			return windowFixed
		}
	}
	return windowRemember
}

func fixedWindowSize(p profiles.Profile) (int, int) {
	if validWindowSize(p.WindowWidth, p.WindowHeight) {
		return p.WindowWidth, p.WindowHeight
	}
	return 960, 640
}

func sessionWindowOptions(p profiles.Profile) mygo.WindowOptions {
	width, height := fixedWindowSize(p)
	opts := mygo.WindowOptions{Title: p.Title(), Width: width, Height: height}
	switch windowSizeMode(p) {
	case windowRemember:
		opts.StateKey = "session-" + p.ID
	case windowMaximized:
		opts.Maximized = true
	}
	return opts
}

func openNativeSession(opts mygo.WindowOptions, mount func(sessionWindow), closed func()) sessionWindow {
	var w *mygo.Window
	opts.Content = ui.View(func() { mount(w) })
	w = mygo.NewWindow(opts)
	// StateKey 也恢复原生全屏。连接阶段保持窗口状态，成功后按设备设置切换视图。
	if opts.StateKey != "" && w.IsFullScreen() {
		w.SetFullScreen(false)
	}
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

func connectionStatus(p profiles.Profile, err error, closeWindow func(), retry func(string, bool)) {
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Padding(24), s.Gap(12)).Children(func() {
		ui.Text(p.Title()).Style(s.FontWeight(s.Bold))
		if err == nil {
			ui.Spinner().Label(locales.Connecting())
			ui.Text(locales.ConnectingToDevice)
			return
		}
		ui.Text(locales.ConnectionFailed(p.Title()+" · "+err.Error())).Style(s.TextColor(s.Palette.Danger), s.BreakAll(true))
		if _, rejected := errors.AsType[*rsa1.RejectedError](err); !rejected {
			ui.Button(locales.Close).OnClick(closeWindow)
			return
		}
		open := ui.NewSignal(false)
		ui.Row().Style(s.Gap(8)).Children(func() {
			ui.Button(locales.Close).Style(s.Height(34)).OnClick(closeWindow)
			ui.PrimaryButton(locales.ReenterPassword).Style(s.Height(34)).OnClick(func() { open.Set(true) })
		})
		ui.Dialog(open, func(panel ui.Element) {
			panel.Style(s.Width(passwordDialogWidth), s.MaxWidth(s.Percent(100)))
			f := newAskForm(p)
			askDialog(f, panel, func() {
				retry(f.pw.Peek(), f.save.Peek())
			}, func() { open.Set(false) })
		})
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
