package ui

import (
	"context"
	"errors"
	"image"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/rehtt/ard/internal/session"
)

// fakeRemote 由 channel 驱动：往 updates 发 Update，或往 errs 发错误。
type fakeRemote struct {
	updates chan session.Update
	errs    chan error
	closed  chan struct{}
	fb      *image.RGBA
	closes  atomic.Int32
}

func newFakeRemote() *fakeRemote {
	return &fakeRemote{
		updates: make(chan session.Update),
		errs:    make(chan error, 1),
		closed:  make(chan struct{}),
		fb:      image.NewRGBA(image.Rect(0, 0, 8, 6)),
	}
}

func (f *fakeRemote) ReadUpdate() (session.Update, error) {
	select {
	case u := <-f.updates:
		return u, nil
	case err := <-f.errs:
		return session.Update{}, err
	case <-f.closed:
		return session.Update{}, errors.New("closed")
	}
}
func (f *fakeRemote) Framebuffer() *image.RGBA { return f.fb }
func (f *fakeRemote) ServerInit() session.ServerInit {
	return session.ServerInit{Width: 8, Height: 6, Name: "测试Mac"}
}
func (f *fakeRemote) Close() error {
	if f.closes.Add(1) == 1 {
		close(f.closed)
	}
	return nil
}

type dialCall struct {
	host, user, password string
	port                 int
}

// setup 创建带假 Dialer 的测试器。dialed 收到每次拨号的参数，reply 决定返回值。
func setup(t *testing.T) (tt *ui.Tester, dialed chan dialCall, reply chan func() (Remote, error)) {
	t.Helper()
	dialed = make(chan dialCall, 4)
	reply = make(chan func() (Remote, error), 4)
	dial := func(_ context.Context, host string, port int, user, password string) (Remote, error) {
		dialed <- dialCall{host, user, password, port}
		return (<-reply)()
	}
	tt = ui.NewTester(App(dial), 480, 320)
	return tt, dialed, reply
}

// until 反复运行帧并让出 CPU，直到 cond 为真；后台 goroutine 的回调通过 Post 在 Frame 中运行。
func until(t *testing.T, tt *ui.Tester, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 200000; i++ {
		tt.Frame()
		if cond() {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("等待超时：%s，文字：%q", what, tt.Texts())
}

func fill(t *testing.T, tt *ui.Tester) {
	t.Helper()
	for _, in := range [][2]string{{"主机", "mac.local"}, {"用户名", "alice"}, {"密码", "s3cret-pw"}} {
		if err := tt.Focus(in[0]); err != nil {
			t.Fatal(err)
		}
		tt.Type(in[1])
	}
}

func connectOK(t *testing.T) (*ui.Tester, *fakeRemote) {
	t.Helper()
	tt, dialed, reply := setup(t)
	fill(t, tt)
	r := newFakeRemote()
	reply <- func() (Remote, error) { return r, nil }
	if err := tt.Click("连接"); err != nil {
		t.Fatal(err)
	}
	<-dialed
	until(t, tt, "会话视图", func() bool { return tt.HasExactText("断开") })
	return tt, r
}

func TestInitialShowsConnectPage(t *testing.T) {
	tt, _, _ := setup(t)
	if !tt.HasExactText("连接") {
		t.Fatalf("应显示连接按钮，实际：%q", tt.Texts())
	}
}

func TestEmptyHostNotDialed(t *testing.T) {
	tt, dialed, _ := setup(t)
	if err := tt.Click("连接"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !hasPrefix(tt, "连接失败：") {
		t.Fatalf("应显示连接失败，实际：%q", tt.Texts())
	}
	select {
	case <-dialed:
		t.Fatal("不应拨号")
	default:
	}
}

func hasPrefix(tt *ui.Tester, prefix string) bool {
	for _, s := range tt.Texts() {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

func TestConnectShowsSession(t *testing.T) {
	tt, dialed, reply := setup(t)
	fill(t, tt)
	r := newFakeRemote()
	reply <- func() (Remote, error) { return r, nil }
	if err := tt.Click("连接"); err != nil {
		t.Fatal(err)
	}
	got := <-dialed
	if got != (dialCall{"mac.local", "alice", "s3cret-pw", 5900}) {
		t.Fatalf("拨号参数 %+v", got)
	}
	until(t, tt, "会话视图", func() bool { return tt.HasExactText("断开") })
	if !tt.HasText("测试Mac") {
		t.Fatalf("应显示会话视图，实际：%q", tt.Texts())
	}
}

func TestDialError(t *testing.T) {
	tt, dialed, reply := setup(t)
	fill(t, tt)
	reply <- func() (Remote, error) { return nil, errors.New("boom") }
	if err := tt.Click("连接"); err != nil {
		t.Fatal(err)
	}
	<-dialed
	until(t, tt, "错误文字", func() bool { return tt.HasExactText("连接失败：boom") })
	for _, s := range tt.Texts() {
		if strings.Contains(s, "s3cret-pw") {
			t.Fatalf("页面文字含密码：%q", s)
		}
	}
}

func TestReadErrorReturnsToConnectPage(t *testing.T) {
	tt, r := connectOK(t)
	r.errs <- errors.New("eof")
	until(t, tt, "断开提示", func() bool { return hasPrefix(tt, "连接已断开：") })
	if !tt.HasExactText("连接") {
		t.Fatalf("应回到连接页，实际：%q", tt.Texts())
	}
}

func TestDisconnectButton(t *testing.T) {
	tt, r := connectOK(t)
	if err := tt.Click("断开"); err != nil {
		t.Fatal(err)
	}
	<-r.closed
	// 读 goroutine 因关闭而返回的错误要被忽略：Frame 让它的回调有机会运行。
	for i := 0; i < 2000; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if r.closes.Load() < 1 {
		t.Fatal("Close 未被调用")
	}
	if !tt.HasExactText("连接") || hasPrefix(tt, "连接已断开") {
		t.Fatalf("实际：%q", tt.Texts())
	}
}

func TestFrameUpdatesBitmap(t *testing.T) {
	tt, r := connectOK(t)
	// 帧缓冲换成 16×12 并报告尺寸变化，顶栏应显示新尺寸。
	r.fb = image.NewRGBA(image.Rect(0, 0, 16, 12))
	r.updates <- session.Update{Resized: true, Rects: []image.Rectangle{r.fb.Rect}}
	until(t, tt, "新尺寸", func() bool { return tt.HasText("16×12") })
}
