package ui

import (
	"github.com/Rehtt/ard-view/ui/locales"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"time"
)

type viewMode uint8

const (
	normalWindow viewMode = iota
	windowedFullscreen
	fullscreen
)

// sessionView 的状态只属于当前会话，所有回调在 UI 线程执行。
type sessionView struct {
	ctx               *ui.Context
	mode              *ui.Signal[viewMode]
	shown             *ui.Signal[bool]
	overEdge, overBar bool
	openMenu          *ui.Signal[bool]
	cancelHide        func()
	setFullscreen     func(bool)
}

func newSessionView(c *ui.Context, setFullscreen func(bool)) *sessionView {
	return &sessionView{ctx: c, mode: ui.NewSignal(normalWindow), shown: ui.NewSignal(false), setFullscreen: setFullscreen}
}

func (v *sessionView) selectMode(next viewMode) {
	prev := v.mode.Peek()
	if prev == next {
		return
	}
	v.stopHide()
	v.overEdge, v.overBar, v.openMenu = false, false, nil
	v.shown.Set(false)
	v.mode.Set(next)
	if v.setFullscreen != nil && (prev == fullscreen || next == fullscreen) {
		v.setFullscreen(next == fullscreen)
	}
}

func (v *sessionView) stopHide() {
	if v.cancelHide != nil {
		v.cancelHide()
		v.cancelHide = nil
	}
}

func (v *sessionView) updateHide() {
	if v.mode.Peek() == normalWindow || !v.shown.Peek() || v.overEdge || v.overBar || v.openMenu != nil {
		v.stopHide()
		return
	}
	if v.cancelHide == nil {
		v.cancelHide = v.ctx.After(500*time.Millisecond, func() { v.cancelHide = nil; v.shown.Set(false) })
	}
}

func (v *sessionView) atEdge(over bool) {
	if v.mode.Peek() == normalWindow || over == v.overEdge {
		return
	}
	v.overEdge = over
	if over {
		v.shown.Set(true)
	}
	v.updateHide()
}

func (v *sessionView) menuButton(label string, build func(*ui.Menu)) {
	if v.mode.Peek() == normalWindow {
		ui.MenuButton(label, build)
		return
	}
	// 浮动顶栏需要跟踪弹出菜单，连同子菜单和 Esc 取消在内。
	open := ui.NewSignal(false)
	setOpen := func(on bool) {
		if on {
			v.openMenu = open
		} else if v.openMenu == open {
			v.openMenu = nil
		}
		v.updateHide()
	}
	ui.Watch(open.Get, func(on, _ bool) { setOpen(on) })
	ui.OnCleanup(func() { setOpen(false) })
	ui.PopoverMenuButton(label, build, ui.PopoverMenuButtonOptions{Open: open})
}

func viewLabels() []string {
	return []string{locales.ViewNormal(), locales.ViewWindowedFullscreen(), locales.ViewFullscreen()}
}

func (a *activeSession) viewMenuButton() {
	v := a.view
	v.menuButton(locales.MenuView(), func(m *ui.Menu) {
		for mode, label := range viewLabels() {
			next := viewMode(mode)
			m.Item(label).Radio(v.mode.Peek() == next).OnClick(func() {
				if !a.closed {
					v.selectMode(next)
					a.img.Focus()
				}
			})
		}
	})
}

func (v *sessionView) toolbar(buttons func()) {
	slide := ui.Animate(&ui.Transition{Pose: true, Animation: ui.Animation{Duration: 150 * time.Millisecond}})
	build := func(floating bool) {
		bar := ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Padding(s.Pad(6, 8)), s.ZIndex(1), s.Background(s.Palette.Surface), slide, s.Exit(s.TranslatePercent(0, -100)))
		if floating {
			bar.Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Enter(s.TranslatePercent(0, -100)))
			bar.OnHover(func(over bool) { v.overBar = over; v.updateHide() })
		}
		bar.Children(buttons)
	}
	ui.Show(func() bool { return v.mode.Get() == normalWindow }, func() { build(false) }, func() { ui.Show(v.shown, func() { build(true) }) })
}
