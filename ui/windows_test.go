package ui

import (
	"github.com/Rehtt/ard-view/ui/locales"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// appTester 将输入交给当前窗口，同时推进所有窗口的事件循环。
type appTester struct {
	*ui.Tester
	home    *ui.Tester
	windows []*testSessionWindow
	pending []func()
	onClose func(*mygo.CloseEvent)
	closed  bool
}

func newAppTester(dial Dialer, store Store) *appTester {
	t := &appTester{}
	t.home = ui.NewTester(app(dial, store, t, t.open), 960, 640)
	t.Tester = t.home
	return t
}
func (t *appTester) open(title string, mount func(sessionWindow), closed func()) sessionWindow {
	w := &testSessionWindow{title: title, app: t, closed: closed}
	t.windows = append(t.windows, w)
	t.pending = append(t.pending, func() {
		if w.closed == nil {
			return
		}
		clip := t.Clipboard()
		w.view = ui.NewTester(func() { mount(w) }, 960, 640)
		w.Focus()
		if clip != "" {
			w.view.SetWindowActive(false)
			w.view.SetClipboard(clip)
			w.view.SetWindowActive(true)
		}
	})
	return w
}
func (t *appTester) Frame() {
	t.home.Frame()
	pending := t.pending
	t.pending = nil
	for _, f := range pending {
		f()
	}
	for _, w := range slices.Clone(t.windows) {
		if w.view != nil {
			w.view.Frame()
		}
	}
}
func (t *appTester) HasText(s string) bool {
	return t.Tester.HasText(s) || strings.Contains(t.title(), s)
}
func (t *appTester) HasExactText(s string) bool { return t.Tester.HasExactText(s) || t.title() == s }
func (t *appTester) title() string {
	for _, w := range t.windows {
		if w.view == t.Tester {
			return w.title
		}
	}
	return ""
}
func (t *appTester) OnClose(f func(*mygo.CloseEvent)) func() {
	t.onClose = f
	return func() { t.onClose = nil }
}
func (t *appTester) requestClose() {
	e := &mygo.CloseEvent{}
	t.onClose(e)
	if !e.DefaultPrevented() {
		t.Close()
	}
}
func (t *appTester) Close() {
	if !t.closed {
		t.closed = true
		t.home.Close()
	}
}

type testSessionWindow struct {
	app                   *appTester
	view                  *ui.Tester
	title                 string
	minimized, fullscreen bool
	closed                func()
}

var setNativeFullscreen func(bool)

func (w *testSessionWindow) IsMinimized() bool { return w.minimized }
func (w *testSessionWindow) Restore()          { w.minimized = false }
func (w *testSessionWindow) Focus() {
	if w.view != nil {
		w.app.SetWindowActive(false)
		w.app.Tester = w.view
		w.view.SetWindowActive(true)
	}
}
func (w *testSessionWindow) SetTitle(s string) { w.title = s }
func (w *testSessionWindow) SetFullScreen(on bool) {
	w.fullscreen = on
	if setNativeFullscreen != nil {
		setNativeFullscreen(on)
	}
}
func (w *testSessionWindow) NativeHandle() uintptr { return 1 }
func (w *testSessionWindow) Close() {
	if w.closed == nil {
		return
	}
	f := w.closed
	w.closed = nil
	f()
	a := w.app
	a.windows = slices.DeleteFunc(a.windows, func(v *testSessionWindow) bool { return v == w })
	if w.view != nil {
		w.view.Close()
	}
	if a.Tester == w.view {
		a.Tester = a.home
		if !a.closed {
			a.home.SetWindowActive(true)
		}
	}
}

// backToHome 把输入切回主窗口，模拟用户点回主界面。
func backToHome(tt *appTester) {
	tt.SetWindowActive(false)
	tt.Tester = tt.home
	tt.home.SetWindowActive(true)
	tt.Frame()
}

func settle(tt *appTester) {
	for i := 0; i < 2000; i++ {
		tt.Frame()
		runtime.Gosched()
	}
}

func TestSessionOpensWindowWithTitle(t *testing.T) {
	tt, _ := connectOK(t)
	if len(tt.windows) != 1 {
		t.Fatalf("窗口数 %d，期望 1", len(tt.windows))
	}
	if title := tt.windows[0].title; !strings.Contains(title, "mac.local") {
		t.Fatalf("窗口标题 %q 应包含会话信息", title)
	}
}

func TestHomeCardShowsInSession(t *testing.T) {
	tt, _ := connectOK(t)
	backToHome(tt)
	if !tt.home.HasText(locales.InSession()) {
		t.Fatalf("主界面应显示 %q，实际：%q", locales.InSession(), tt.home.Texts())
	}
}

func TestReconnectActivatesExistingWindow(t *testing.T) {
	tt, dialed, reply := setup(t)
	connectCard(t, tt, dialed, reply, "mac.local")
	backToHome(tt)
	w := tt.windows[0]
	w.minimized = true
	doubleClick(t, tt, "mac.local")
	settle(tt)
	select {
	case d := <-dialed:
		t.Fatalf("不应再次拨号：%+v", d)
	default:
	}
	if len(tt.windows) != 1 {
		t.Fatalf("窗口数 %d，期望 1", len(tt.windows))
	}
	if w.minimized {
		t.Fatal("最小化的窗口应被还原")
	}
	if tt.Tester != w.view {
		t.Fatal("会话窗口应获得焦点")
	}
}

func TestCloseSessionWindowDisconnects(t *testing.T) {
	tt, dialed, reply := setup(t)
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	tt.windows[0].Close()
	<-r.closed
	settle(tt)
	if r.closes.Load() < 1 {
		t.Fatal("Close 未被调用")
	}
	if len(tt.windows) != 0 {
		t.Fatalf("窗口数 %d，期望 0", len(tt.windows))
	}
	if tt.home.HasText(locales.InSession()) {
		t.Fatalf("不应再显示 %q：%q", locales.InSession(), tt.home.Texts())
	}
	// 可以再次连接。
	connectCard(t, tt, dialed, reply, "mac.local")
	if len(tt.windows) != 1 {
		t.Fatalf("重连后窗口数 %d，期望 1", len(tt.windows))
	}
}

func TestQuitWithSessionsAsksConfirm(t *testing.T) {
	tt, dialed, reply := setup(t)
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	backToHome(tt)
	tt.requestClose()
	tt.Frame()
	if tt.closed {
		t.Fatal("有会话时不应直接关闭主窗口")
	}
	if !tt.home.HasText(locales.ConfirmQuitSessions(1)) {
		t.Fatalf("应弹出确认框：%q", tt.home.Texts())
	}
	if err := tt.Click(locales.Cancel()); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if tt.closed || r.closes.Load() != 0 {
		t.Fatal("取消后不应退出或断开")
	}
	tt.requestClose()
	tt.Frame()
	if err := tt.Click(locales.DisconnectAndQuit()); err != nil {
		t.Fatal(err)
	}
	<-r.closed
	settle(tt)
	if !tt.closed {
		t.Fatal("主窗口应关闭")
	}
	if r.closes.Load() < 1 {
		t.Fatal("会话应断开")
	}
}
