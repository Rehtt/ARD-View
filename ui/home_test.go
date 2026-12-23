package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rehtt/ard-view/internal/profiles"
	"github.com/Rehtt/ard-view/internal/session"
	"github.com/Rehtt/ard-view/internal/winhook"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

// fakeRemote 由 channel 驱动：往 updates 发 Update，或往 errs 发错误。
type fakeRemote struct {
	updates chan session.Update
	errs    chan error
	closed  chan struct{}
	fb      *image.RGBA
	closes  atomic.Int32

	mu         sync.Mutex
	sent       []sentEvent
	keys       []keyCall // 与 sent 分开记录；顺序检查见 order
	order      []string  // 键盘和指针调用的先后
	noScr      bool      // 为真时 ServerInit 不声明接受滚轮
	noFileCopy bool      // 为真时 ServerInit 不声明接受 0x22 文件传输
	rtt        time.Duration
	rttOK      bool
	bytes      uint64
	bytesOK    bool

	fetches int                         // FetchPasteboard 调用次数
	clips   []session.PasteboardContent // SendPasteboard 收到的内容
	scales  []float64                   // SetServerScaling 收到的系数

	displayCalls []displayCall // SetDisplay 的调用

	fileCopies []session.FileCopyMessage // SendFileCopy 的调用（Payload 已复制）
}

func (f *fakeRemote) SendFileCopy(m session.FileCopyMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m.Payload = append([]byte(nil), m.Payload...)
	f.fileCopies = append(f.fileCopies, m)
	return nil
}

func (f *fakeRemote) fileCopyCalls() []session.FileCopyMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]session.FileCopyMessage, len(f.fileCopies))
	for i, m := range f.fileCopies {
		m.Payload = append([]byte(nil), m.Payload...)
		out[i] = m
	}
	return out
}

func (f *fakeRemote) FetchPasteboard() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetches++
	return nil
}

func (f *fakeRemote) SendPasteboard(content session.PasteboardContent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clips = append(f.clips, content)
	return nil
}

func (f *fakeRemote) SetServerScaling(factor float64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scales = append(f.scales, factor)
	return nil
}

// displayCall 是一次 SetDisplay 调用。
type displayCall struct {
	all bool
	id  uint32
}

func (f *fakeRemote) SetDisplay(all bool, id uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.displayCalls = append(f.displayCalls, displayCall{all, id})
	return nil
}

func (f *fakeRemote) displaySent() []displayCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.displayCalls)
}

func (f *fakeRemote) scaleCalls() []float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.scales)
}

func (f *fakeRemote) fetchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetches
}

func (f *fakeRemote) sentContents() []session.PasteboardContent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]session.PasteboardContent(nil), f.clips...)
}

// sentClips 返回发出内容的文本；有图片时测试失败，供纯文本测试使用。
func (f *fakeRemote) sentClips(t *testing.T) []string {
	t.Helper()
	var texts []string
	for _, c := range f.sentContents() {
		if len(c.PNG) != 0 {
			t.Fatalf("纯文本测试不应发出图片：%+v", c)
		}
		texts = append(texts, c.Text)
	}
	return texts
}

func (f *fakeRemote) BytesRead() (uint64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bytes, f.bytesOK
}

func (f *fakeRemote) setBytes(n uint64, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bytes, f.bytesOK = n, ok
}

func (f *fakeRemote) RTT() (time.Duration, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.rtt, f.rttOK
}

func (f *fakeRemote) setRTT(rtt time.Duration, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rtt, f.rttOK = rtt, ok
}

// sentEvent 记录一次 SendPointer 或 SendScroll 调用。
type sentEvent struct {
	scroll bool
	mask   uint8
	dx, dy int
	x, y   int
}

// keyCall 记录一次 SendKey 调用。
type keyCall struct {
	keysym uint32
	down   bool
}

func (f *fakeRemote) SendKey(keysym uint32, down bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, keyCall{keysym, down})
	f.order = append(f.order, "key")
	return nil
}

func (f *fakeRemote) keyCalls() []keyCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]keyCall(nil), f.keys...)
}

func (f *fakeRemote) SendPointer(mask uint8, x, y int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "pointer")
	f.sent = append(f.sent, sentEvent{mask: mask, x: x, y: y})
	return nil
}

func (f *fakeRemote) SendScroll(dx, dy, x, y int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "scroll")
	f.sent = append(f.sent, sentEvent{scroll: true, dx: dx, dy: dy, x: x, y: y})
	return nil
}

// events 返回已收到的指针和滚轮事件，相邻且完全相同（mask、坐标都相同）的指针事件折叠成一条。
// tester 的悬停移动和按下前的移动是否被 Queue 合并取决于发送 goroutine 的时序，
// 折叠后断言不依赖时序；按下、抬起的 mask 与坐标不受影响。滚轮事件不折叠。
func (f *fakeRemote) events() []sentEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sentEvent
	for _, e := range f.sent {
		if n := len(out); n > 0 && !e.scroll && out[n-1] == e {
			continue
		}
		out = append(out, e)
	}
	return out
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
	si := session.ServerInit{Width: 8, Height: 6, Name: "测试Mac"}
	if !f.noScr {
		si.Commands[0x17/8] |= 0x80 >> (0x17 % 8)
	}
	if !f.noFileCopy {
		si.Commands[0x22/8] |= 0x80 >> (0x22 % 8)
	}
	return si
}
func (f *fakeRemote) Close() error {
	if f.closes.Add(1) == 1 {
		close(f.closed)
	}
	return nil
}

type dialCall struct {
	host, user, password  string
	port                  int
	adaptive              bool
	hp                    bool
	noFramebufferRequests bool
	virtual               bool
	hevc                  bool
}

// testPW 是测试用的假密码。
const testPW = "test-password-123"

type pwCall struct{ id, pw string }

// fakeStore 是内存里的 Store，记录所有调用。
type fakeStore struct {
	mu      sync.Mutex
	data    profiles.Data
	loadErr error
	secrets map[string]string
	pwErr   error // 非空时 Password 返回它
	saves   []profiles.Data
	sets    []pwCall
	dels    []string
}

// devProfile 是预置的设备：mac.local，alice，保存了密码。
func devProfile() profiles.Profile {
	return profiles.Profile{ID: "dev1", Host: "mac.local", User: "alice", SavePassword: true}
}

func newFakeStore(ps ...profiles.Profile) *fakeStore {
	st := &fakeStore{secrets: map[string]string{}}
	st.data = profiles.Data{Version: 1, Profiles: ps, Settings: profiles.DefaultSettings()}
	for _, p := range ps {
		if p.SavePassword {
			st.secrets[p.ID] = testPW
		}
	}
	return st
}

func (f *fakeStore) Load() (profiles.Data, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.loadErr != nil {
		return profiles.Data{}, f.loadErr
	}
	d := f.data
	d.Profiles = slices.Clone(d.Profiles)
	return d, nil
}

func (f *fakeStore) Save(d profiles.Data) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	d.Profiles = slices.Clone(d.Profiles)
	f.saves = append(f.saves, d)
	return nil
}

func (f *fakeStore) Password(id string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pwErr != nil {
		return "", f.pwErr
	}
	pw, ok := f.secrets[id]
	if !ok {
		return "", ErrNoPassword
	}
	return pw, nil
}

func (f *fakeStore) SetPassword(id, pw string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets = append(f.sets, pwCall{id, pw})
	f.secrets[id] = pw
	return nil
}

func (f *fakeStore) DeletePassword(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dels = append(f.dels, id)
	delete(f.secrets, id)
	return nil
}

func (f *fakeStore) saveCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.saves)
}

// last 返回最近一次 Save 收到的数据。
func (f *fakeStore) last() (profiles.Data, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.saves) == 0 {
		return profiles.Data{}, false
	}
	return f.saves[len(f.saves)-1], true
}

func (f *fakeStore) setCalls() []pwCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sets)
}

func (f *fakeStore) delCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.dels)
}

// untilSaved 等最近一次保存的数据满足 cond，返回该数据。
func untilSaved(t *testing.T, tt *appTester, st *fakeStore, what string, cond func(profiles.Data) bool) profiles.Data {
	t.Helper()
	var got profiles.Data
	until(t, tt, what, func() bool {
		d, ok := st.last()
		got = d
		return ok && cond(d)
	})
	return got
}

// setupWith 创建带假 Dialer 和给定 Store 的测试器。dialed 收到每次拨号的参数，reply 决定返回值。
func setupWith(t *testing.T, st *fakeStore) (tt *appTester, dialed chan dialCall, reply chan func() (Remote, error)) {
	t.Helper()
	dialed = make(chan dialCall, 4)
	reply = make(chan func() (Remote, error), 4)
	dial := func(_ context.Context, host string, port int, user, password string, opts session.Options) (Remote, error) {
		dialed <- dialCall{host, user, password, port, opts.Adaptive, opts.HighPerformance, opts.NoFramebufferRequests, opts.VirtualDisplay, opts.HEVC}
		return (<-reply)()
	}
	oldMem := memoryUsage
	memoryUsage = func() uint64 { return 12*1024*1024 + 512*1024 }
	t.Cleanup(func() { memoryUsage = oldMem })
	// 与应用默认窗口一致；窄窗口下顶栏按钮会把"断开"挤出窗口。
	tt = newAppTester(dial, st)
	return tt, dialed, reply
}

// setup 创建带一台预置设备（mac.local，已保存密码）的测试器。
func setup(t *testing.T) (tt *appTester, dialed chan dialCall, reply chan func() (Remote, error)) {
	t.Helper()
	return setupWith(t, newFakeStore(devProfile()))
}

// until 反复运行帧并让出 CPU，直到 cond 为真；后台 goroutine 的回调通过 Post 在 Frame 中运行。
func until(t *testing.T, tt *appTester, what string, cond func() bool) {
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

// waitDial 运行帧直到收到一次拨号。
func waitDial(t *testing.T, tt *appTester, dialed chan dialCall) dialCall {
	t.Helper()
	for i := 0; i < 200000; i++ {
		tt.Frame()
		select {
		case d := <-dialed:
			return d
		default:
			runtime.Gosched()
		}
	}
	t.Fatalf("等待拨号超时，文字：%q", tt.Texts())
	return dialCall{}
}

// doubleClick 双击标题为 title 的卡片。
func doubleClick(t *testing.T, tt *appTester, title string) {
	t.Helper()
	r, ok := tt.Find(title)
	if !ok {
		t.Fatalf("找不到卡片 %q，文字：%q", title, tt.Texts())
	}
	// 先单击选中，再双击；这样重新挂载后的网格也一定已经布局完。
	tt.ClickAt(r.Center())
	tt.ClickCount(r.Center(), 2)
}

// menuPick 右键点卡片并选菜单项。
func menuPick(t *testing.T, tt *appTester, title string, path ...string) {
	t.Helper()
	if err := tt.RightClick(title); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem(path...); err != nil {
		t.Fatal(err)
	}
}

// connectCard 双击卡片并让假 Dialer 返回新的假 Remote，等到会话视图出现。
func connectCard(t *testing.T, tt *appTester, dialed chan dialCall, reply chan func() (Remote, error), title string) (*fakeRemote, dialCall) {
	t.Helper()
	r := newFakeRemote()
	reply <- func() (Remote, error) { return r, nil }
	doubleClick(t, tt, title)
	got := waitDial(t, tt, dialed)
	until(t, tt, "会话视图", func() bool { return tt.HasExactText("断开") })
	return r, got
}

func typeInto(t *testing.T, tt *appTester, label, text string) {
	t.Helper()
	if err := tt.Focus(label); err != nil {
		t.Fatal(err)
	}
	tt.Type(text)
}

func connectOK(t *testing.T) (*appTester, *fakeRemote) {
	t.Helper()
	tt, dialed, reply := setup(t)
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	return tt, r
}

func TestInitialShowsDeviceList(t *testing.T) {
	tt, _, _ := setup(t)
	if !tt.HasExactText("保存的设备") || !tt.HasExactText("mac.local") || !tt.HasExactText("alice") {
		t.Fatalf("应显示设备卡片，实际：%q", tt.Texts())
	}
	if tt.HasExactText("还没有保存的设备，点 + 添加") {
		t.Fatal("有设备时不应显示空提示")
	}
}

func TestEmptyListShowsHint(t *testing.T) {
	tt, _, _ := setupWith(t, newFakeStore())
	if !tt.HasExactText("还没有保存的设备，点 + 添加") {
		t.Fatalf("应显示空提示，实际：%q", tt.Texts())
	}
}

// clearField 清空文本框。
func clearField(t *testing.T, tt *appTester, label string) {
	t.Helper()
	if err := tt.Focus(label); err != nil {
		t.Fatal(err)
	}
	tt.Key(ui.Ctrl, ui.KeyA)
	tt.Key(0, ui.KeyBackspace)
}

// 编辑对话框的校验：错误显示在对话框里，不保存、不关闭、不拨号。
func TestEditValidation(t *testing.T) {
	cases := []struct {
		name  string
		input map[string]string
		want  string
	}{
		{"空主机", map[string]string{"用户名": "bob"}, "主机不能为空"},
		{"坏端口", map[string]string{"主机": "h", "端口": "x", "用户名": "bob"}, "端口必须是 1 到 65535 的整数"},
		{"端口越界", map[string]string{"主机": "h", "端口": "70000", "用户名": "bob"}, "端口必须是 1 到 65535 的整数"},
		{"空用户名", map[string]string{"主机": "h"}, "用户名不能为空"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newFakeStore()
			tt, dialed, _ := setupWith(t, st)
			if err := tt.Click("添加设备"); err != nil {
				t.Fatal(err)
			}
			for label, text := range tc.input {
				if label == "端口" {
					clearField(t, tt, label)
				}
				typeInto(t, tt, label, text)
			}
			if err := tt.Click("保存"); err != nil {
				t.Fatal(err)
			}
			if !tt.HasExactText(tc.want) {
				t.Fatalf("应显示 %q，实际：%q", tc.want, tt.Texts())
			}
			if !tt.HasExactText("取消") {
				t.Fatal("校验失败时对话框应保持打开")
			}
			for i := 0; i < 200; i++ {
				tt.Frame()
				runtime.Gosched()
			}
			if st.saveCount() != 0 {
				t.Fatal("校验失败不应保存")
			}
			select {
			case <-dialed:
				t.Fatal("不应拨号")
			default:
			}
		})
	}
}

func hasPrefix(tt *appTester, prefix string) bool {
	for _, s := range tt.Texts() {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

func TestConnectShowsSession(t *testing.T) {
	tt, dialed, reply := setup(t)
	_, got := connectCard(t, tt, dialed, reply, "mac.local")
	if got != (dialCall{"mac.local", "alice", testPW, 5900, false, false, false, false, false}) {
		t.Fatalf("拨号参数 %+v", got)
	}
	if !tt.HasText("mac.local") {
		t.Fatalf("应显示会话视图，实际：%q", tt.Texts())
	}
	for i := 0; i < 20; i++ {
		tt.Frame()
	}
	if tt.HasText("HP：") {
		t.Fatalf("标准会话不应有诊断行：%q", tt.Texts())
	}
}

func TestConnectViaContextMenu(t *testing.T) {
	tt, dialed, reply := setup(t)
	r := newFakeRemote()
	reply <- func() (Remote, error) { return r, nil }
	menuPick(t, tt, "mac.local", "连接")
	if got := waitDial(t, tt, dialed); got.host != "mac.local" || got.password != testPW {
		t.Fatalf("拨号参数 %+v", got)
	}
	until(t, tt, "会话视图", func() bool { return tt.HasExactText("断开") })
}

func TestContextMenuItems(t *testing.T) {
	tt, _, _ := setup(t)
	if err := tt.RightClick("mac.local"); err != nil {
		t.Fatal(err)
	}
	if got := tt.Menu(); !slices.Equal(got, []string{"连接", "-", "配置…", "复制", "删除…"}) {
		t.Fatalf("右键菜单 = %q", got)
	}
}

func TestEnterConnects(t *testing.T) {
	tt, dialed, reply := setup(t)
	r := newFakeRemote()
	reply <- func() (Remote, error) { return r, nil }
	if err := tt.Click("mac.local"); err != nil { // 选中
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyEnter)
	waitDial(t, tt, dialed)
	until(t, tt, "会话视图", func() bool { return tt.HasExactText("断开") })
}

func TestDialError(t *testing.T) {
	tt, dialed, reply := setup(t)
	reply <- func() (Remote, error) { return nil, errors.New("boom") }
	doubleClick(t, tt, "mac.local")
	waitDial(t, tt, dialed)
	until(t, tt, "错误文字", func() bool { return tt.HasExactText("连接失败：mac.local · boom") })
	for _, s := range tt.Texts() {
		if strings.Contains(s, testPW) {
			t.Fatalf("页面文字含密码：%q", s)
		}
	}
	if _, ok := tt.Find("连接中"); ok {
		t.Fatal("失败后不应再显示连接中")
	}
}

func TestConnectingShown(t *testing.T) {
	tt, dialed, reply := setup(t)
	doubleClick(t, tt, "mac.local")
	waitDial(t, tt, dialed)
	if len(tt.windows) != 1 || !tt.windows[0].view.HasExactText("正在连接…") || tt.home.HasText("正在远程") {
		t.Fatal("设备卡片拨号期间应打开加载窗口")
	}
	w := tt.windows[0]
	if _, ok := tt.Find("连接中"); !ok {
		t.Fatal("拨号期间应显示旋转指示")
	}
	reply <- func() (Remote, error) { return nil, errors.New("x") }
	until(t, tt, "错误文字", func() bool { return tt.HasExactText("连接失败：mac.local · x") })
	if len(tt.windows) != 1 || tt.windows[0] != w || !w.view.HasText("mac.local · x") {
		t.Fatal("失败应使用原加载窗口")
	}
	if _, ok := tt.Find("连接中"); ok {
		t.Fatal("失败后不应再显示旋转指示")
	}
}

func TestReadErrorReturnsToDeviceList(t *testing.T) {
	tt, r := connectOK(t)
	r.errs <- errors.New("eof")
	until(t, tt, "断开提示", func() bool { return hasPrefix(tt, "连接已断开：") })
	if !tt.HasExactText("保存的设备") || !tt.HasExactText("mac.local") {
		t.Fatalf("应回到设备页，实际：%q", tt.Texts())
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
	if !tt.HasExactText("保存的设备") || hasPrefix(tt, "连接已断开") {
		t.Fatalf("实际：%q", tt.Texts())
	}
}

type scrollWriteFailure struct{ *fakeRemote }

func (scrollWriteFailure) SendScroll(int, int, int, int) error {
	return errors.New("滚轮写入失败")
}

func TestInputWriteFailureShowsCause(t *testing.T) {
	tt, dialed, reply := setup(t)
	defer tt.Close()
	r := newFakeRemote()
	reply <- func() (Remote, error) { return scrollWriteFailure{r}, nil }
	doubleClick(t, tt, "mac.local")
	waitDial(t, tt, dialed)
	until(t, tt, "会话视图", func() bool { return tt.HasExactText("断开") })
	box := withFrame(t, tt, r, 80, 60)
	tt.Wheel(box.Center(), 0, 40, false, 0)
	until(t, tt, "原始输入错误", func() bool { return tt.HasExactText("连接已断开：mac.local · 滚轮写入失败") })
	if !tt.HasExactText("保存的设备") || r.closes.Load() != 1 {
		t.Fatalf("断开后页面 %q，Close 调用 %d 次", tt.Texts(), r.closes.Load())
	}
}

func TestFrameUpdatesBitmap(t *testing.T) {
	tt, r := connectOK(t)
	// 帧缓冲换成 16×12 并报告尺寸变化，顶栏应显示新尺寸。
	r.fb = image.NewRGBA(image.Rect(0, 0, 16, 12))
	r.updates <- session.Update{Resized: true, Rects: []image.Rectangle{r.fb.Rect}}
	until(t, tt, "新尺寸", func() bool { return tt.HasText("16×12") })
}

func TestSessionStats(t *testing.T) {
	tt, remote := connectOK(t)
	defer tt.Close()
	checkHeader := func(want string) {
		t.Helper()
		if !tt.HasExactText(want) {
			t.Fatalf("期望顶栏 %q，实际：%q", want, tt.Texts())
		}
	}
	nextTick := func() {
		t.Helper()
		remaining, ok := tt.NextTimer()
		if !ok || tt.Timers() != 1 {
			t.Fatalf("期望一个统计定时器，实际：%d", tt.Timers())
		}
		tt.Advance(remaining)
	}
	checkHeader("mac.local 8×6")
	tt.Advance(900 * time.Millisecond)
	if tt.HasText("帧/秒") {
		t.Fatalf("首秒内不应有帧率，实际：%q", tt.Texts())
	}
	nextTick()
	checkHeader("mac.local 8×6 · 0 帧/秒 · 延迟 -- · 网速 -- · 时长 00:01 · 内存 12.5 MB")

	remote.setRTT(3400*time.Microsecond, true)
	for width := 16; width <= 18; width++ {
		withFrame(t, tt, remote, width, 12)
	}
	nextTick()
	checkHeader("mac.local 18×12 · 3 帧/秒 · 延迟 3 ms · 网速 -- · 时长 00:02 · 内存 12.5 MB")

	remote.setRTT(500*time.Microsecond, true)
	nextTick()
	checkHeader("mac.local 18×12 · 0 帧/秒 · 延迟 <1 ms · 网速 -- · 时长 00:03 · 内存 12.5 MB")
	remote.setRTT(3500*time.Microsecond, true)
	// 在主线程取帧前连续发布两次，只有最后一次会交给 Bitmap.Update。
	update := session.Update{Rects: []image.Rectangle{remote.fb.Rect}}
	remote.updates <- update
	sendUpdate(tt, remote, update)
	nextTick()
	checkHeader("mac.local 18×12 · 1 帧/秒 · 延迟 4 ms · 网速 -- · 时长 00:04 · 内存 12.5 MB")
	remote.setRTT(0, false)
	nextTick()
	checkHeader("mac.local 18×12 · 0 帧/秒 · 延迟 -- · 网速 -- · 时长 00:05 · 内存 12.5 MB")

	if err := tt.Click("断开"); err != nil {
		t.Fatal(err)
	}
	if count := tt.Timers(); count != 0 {
		t.Fatalf("断开后仍有 %d 个定时器", count)
	}
}

// withFrame 连接后让假 Remote 送来一帧 w×h，等顶栏显示该尺寸，返回图像元素的框。
func withFrame(t *testing.T, tt *appTester, r *fakeRemote, w, h int) ui.Rect {
	t.Helper()
	r.fb = image.NewRGBA(image.Rect(0, 0, w, h))
	sendUpdate(tt, r, session.Update{Resized: true, Rects: []image.Rectangle{r.fb.Rect}})
	if !tt.HasText(fmt.Sprintf("%d×%d", w, h)) {
		t.Fatalf("帧尺寸未更新为 %d×%d，实际：%q", w, h, tt.Texts())
	}
	box, ok := tt.Find("远程画面")
	if !ok {
		t.Fatal("找不到画面元素")
	}
	return box
}

// 下一次 ReadUpdate 接到空更新时，前一次更新的主线程回调已经入队。
func sendUpdate(tt *appTester, remote *fakeRemote, update session.Update) {
	remote.updates <- update
	remote.updates <- session.Update{}
	tt.Frame()
}

func checkCursor(t *testing.T, tt *appTester, want ui.Rect) {
	t.Helper()
	got, found := tt.Find("远程光标")
	visible := want.W > 0
	if found != visible || got != want || (tt.Cursor() == s.CursorNone) != visible {
		t.Fatalf("远程光标：找到=%t，框=%+v，系统光标=%v；期望可见=%t，框=%+v", found, got, tt.Cursor(), visible, want)
	}
}

func TestRemoteCursor(t *testing.T) {
	tt, remote := connectOK(t)
	defer func() { _ = remote.Close() }()
	tt.Resize(400, 320)
	box := withFrame(t, tt, remote, 200, 100)
	if box.X != 0 || box.W != 400 || box.Y <= 0 || box.Y+box.H != 320 || box.H <= 200 {
		t.Fatalf("画面应铺满顶栏下方且有上下黑边：%+v", box)
	}
	center := box.Center()
	tt.MoveTo(center)
	checkCursor(t, tt, ui.Rect{})
	store := session.CursorImage{CacheID: 1000, Store: true, HotX: 2, HotY: 3, Width: 4, Height: 6, Image: image.NewRGBA(image.Rect(0, 0, 4, 6))}
	send := func(cursors ...session.CursorImage) {
		sendUpdate(tt, remote, session.Update{Cursors: cursors})
	}
	send(store)
	// 400 DIP / 200 像素 = 2；热点 (2,3) 在指针左上方 (4,6) DIP。
	first := ui.Rect{X: center.X - 4, Y: center.Y - 6, W: 8, H: 12}
	checkCursor(t, tt, first)
	tt.MoveTo(ui.Point{X: center.X, Y: box.Y + 1})
	checkCursor(t, tt, ui.Rect{})
	tt.MoveTo(center)
	checkCursor(t, tt, first)
	tt.MoveTo(ui.Point{X: center.X, Y: 1})
	checkCursor(t, tt, ui.Rect{})
	tt.MoveTo(center)
	second := session.CursorImage{CacheID: 1001, Store: true, Width: 3, Height: 8, Image: image.NewRGBA(image.Rect(0, 0, 3, 8))}
	send(second)
	checkCursor(t, tt, ui.Rect{X: center.X, Y: center.Y, W: 6, H: 16})
	send(second, session.CursorImage{CacheID: 1000})
	checkCursor(t, tt, first)
	send(session.CursorImage{CacheID: 7777}, session.CursorImage{CacheID: 1000, Store: true})
	checkCursor(t, tt, first)
	sendUpdate(tt, remote, session.Update{Layout: &session.Layout{PointsWidth: 100, PixelWidth: 200}})
	checkCursor(t, tt, ui.Rect{X: center.X - 8, Y: center.Y - 12, W: 16, H: 24})
	sendUpdate(tt, remote, session.Update{Layout: &session.Layout{PixelWidth: 200}})
	checkCursor(t, tt, first)

	tt.PressButton(center, 0, 1)
	to := ui.Point{X: center.X + 20, Y: center.Y + 10}
	tt.MoveTo(to)
	checkCursor(t, tt, ui.Rect{X: to.X - 4, Y: to.Y - 6, W: 8, H: 12})
	tt.ReleaseButton(to, 0)
	until(t, tt, "拖动并抬起", func() bool {
		events := remote.events()
		return len(events) >= 3 && events[len(events)-1] == (sentEvent{x: 110, y: 55})
	})
	events := remote.events()
	if !slices.Contains(events, sentEvent{mask: 1, x: 100, y: 50}) || !slices.Contains(events, sentEvent{mask: 1, x: 110, y: 55}) || !tt.Focused("远程画面") {
		t.Fatalf("覆盖层不应拦截画面的点击、拖动或焦点：%+v", events)
	}
}

func TestCursorBeforeFrame(t *testing.T) {
	tt, remote := connectOK(t)
	defer func() { _ = remote.Close() }()
	tt.Resize(400, 320)
	box, ok := tt.Find("远程画面")
	if !ok {
		t.Fatal("找不到远程画面")
	}
	center := box.Center()
	tt.MoveTo(center)
	sendUpdate(tt, remote, session.Update{Cursors: []session.CursorImage{
		{CacheID: 1234, Store: true, Width: 4, Height: 6, Image: image.NewRGBA(image.Rect(0, 0, 4, 6))},
	}})
	checkCursor(t, tt, ui.Rect{})
	withFrame(t, tt, remote, 200, 100)
	checkCursor(t, tt, ui.Rect{X: center.X, Y: center.Y, W: 8, H: 12})
}

// waitEvents 反复运行帧，直到假 Remote 收到 n 个事件（发送在独立 goroutine）。
func waitEvents(t *testing.T, tt *appTester, r *fakeRemote, n int) []sentEvent {
	t.Helper()
	until(t, tt, "发送事件", func() bool { return len(r.events()) >= n })
	return r.events()
}

// 帧缓冲 200×100，图像元素铺满窗口剩余区域（宽 480，高随顶栏而定）。
// 宽高比 2:1，若框比 2:1 更高，则上下有黑边；scale = 480/200 = 2.4 时高 240。
// 窗口 480×320，顶栏之后的框高小于 320，所以先按框算出 scale 和偏移。
func expect(box ui.Rect, p ui.Point, fbW, fbH int) (int, int) {
	scale := box.W / float32(fbW)
	if s := box.H / float32(fbH); s < scale {
		scale = s
	}
	ox := (box.W - float32(fbW)*scale) / 2
	oy := (box.H - float32(fbH)*scale) / 2
	return int((p.X-box.X-ox)/scale + 1e-3), int((p.Y-box.Y-oy)/scale + 1e-3)
}

func TestClickButtons(t *testing.T) {
	for _, tc := range []struct {
		button int
		mask   uint8
	}{{0, 0x01}, {1, 0x02}, {2, 0x04}} {
		tt, r := connectOK(t)
		box := withFrame(t, tt, r, 200, 100)
		p := box.Center()
		wx, wy := expect(box, p, 200, 100)
		tt.PressButton(p, tc.button, 1)
		tt.ReleaseButton(p, tc.button)
		got := waitEvents(t, tt, r, 3)
		// 移动事件可能先于按下由悬停产生，只比较最后三个。
		got = got[len(got)-3:]
		want := []sentEvent{{x: wx, y: wy}, {mask: tc.mask, x: wx, y: wy}, {x: wx, y: wy}}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("按键 %d：第 %d 个事件 %+v，期望 %+v（全部 %+v）", tc.button, i, got[i], want[i], got)
			}
		}
		// 中心点应在帧缓冲中心 (100, 50)。
		if wx != 100 || wy != 50 {
			t.Fatalf("手算中心 (%d,%d)", wx, wy)
		}
	}
}

func TestDragSendsMovesWithMask(t *testing.T) {
	tt, r := connectOK(t)
	box := withFrame(t, tt, r, 200, 100)
	// 起点是帧缓冲 (100,50)，终点 (120,60)；按框算出缩放，再换算成 DIP 偏移。
	scale := box.W / 200
	if s := box.H / 100; s < scale {
		scale = s
	}
	from := box.Center()
	mid := ui.Point{X: from.X + 10*scale, Y: from.Y + 5*scale}
	to := ui.Point{X: from.X + 20*scale, Y: from.Y + 10*scale}
	tt.PressButton(from, 0, 1)
	tt.MoveTo(mid)
	tt.MoveTo(to)
	tt.ReleaseButton(to, 0)
	until(t, tt, "抬起事件", func() bool {
		e := r.events()
		return len(e) > 0 && e[len(e)-1] == sentEvent{x: 120, y: 60}
	})
	ev := r.events()
	// 中间的移动可能被合并，所以只检查首尾和按下期间的 mask 与终点。
	if ev[0] != (sentEvent{x: 100, y: 50}) || ev[1] != (sentEvent{mask: 1, x: 100, y: 50}) {
		t.Fatalf("开头事件不对：%+v", ev)
	}
	last := ev[len(ev)-2]
	if last != (sentEvent{mask: 1, x: 120, y: 60}) {
		t.Fatalf("抬起前的最后一个按下事件 %+v", last)
	}
	for _, e := range ev[1 : len(ev)-1] {
		if e.mask != 1 {
			t.Fatalf("按下期间的事件 mask 应为 1：%+v", ev)
		}
	}
}

func TestClickOnBlackBarIgnored(t *testing.T) {
	tt, r := connectOK(t)
	// 帧 100×100 在宽框里左右有黑边。
	box := withFrame(t, tt, r, 100, 100)
	if box.W <= box.H {
		t.Skip("框不够宽，没有左右黑边")
	}
	p := ui.Point{X: box.X + 2, Y: box.Y + box.H/2}
	tt.PressButton(p, 0, 1)
	tt.ReleaseButton(p, 0)
	for _, e := range r.events() {
		if e.mask != 0 {
			t.Fatalf("黑边点击不应发送按下：%+v", e)
		}
	}
}

func TestWheel(t *testing.T) {
	tt, r := connectOK(t)
	box := withFrame(t, tt, r, 200, 100)
	p := box.Center()
	tt.Wheel(p, 0, 40, false, 0) // 一格 40 DIP，向下
	got := waitEvents(t, tt, r, 1)
	var sc []sentEvent
	for _, e := range got {
		if e.scroll {
			sc = append(sc, e)
		}
	}
	if len(sc) != 1 || sc[0].dx != 0 || sc[0].dy != 40 {
		t.Fatalf("滚轮事件 %+v，期望 dy=40, dx=0", sc)
	}
	if wx, wy := expect(box, p, 200, 100); sc[0].x != wx || sc[0].y != wy {
		t.Fatalf("滚轮坐标 (%d,%d)，期望 (%d,%d)", sc[0].x, sc[0].y, wx, wy)
	}
}

func TestReverseScroll(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, dialed, reply := setupWith(t, st)
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	box := withFrame(t, tt, r, 200, 100)
	if err := tt.Click("输入"); err != nil {
		t.Fatal(err)
	}
	if menuChecked(t, tt)["滚轮反向"] {
		t.Fatal("滚轮反向默认不应勾选")
	}
	if err := tt.ChooseMenuItem("滚轮反向"); err != nil {
		t.Fatal(err)
	}
	if !tt.Focused("远程画面") {
		t.Fatal("切换滚轮方向后焦点应回到画面")
	}
	untilSaved(t, tt, st, "保存滚轮反向", func(d profiles.Data) bool { return d.Settings.ReverseScroll })
	if err := tt.Click("输入"); err != nil {
		t.Fatal(err)
	}
	if !menuChecked(t, tt)["滚轮反向"] {
		t.Fatal("滚轮反向应勾选")
	}
	tt.Key(0, ui.KeyEscape)
	for range 3 {
		tt.Wheel(box.Center(), 0.4, -0.8, true, 0)
	}
	var scrolls []sentEvent
	until(t, tt, "收到反向滚轮事件", func() bool {
		scrolls = slices.DeleteFunc(r.events(), func(e sentEvent) bool { return !e.scroll })
		return len(scrolls) >= 2
	})
	if len(scrolls) != 2 || scrolls[0].dx != 0 || scrolls[0].dy != 1 || scrolls[1].dx != -1 || scrolls[1].dy != 1 {
		t.Fatalf("滚轮事件 %+v，期望 (0,1) 和 (-1,1)", scrolls)
	}
}

func TestPreciseWheelAccumulates(t *testing.T) {
	tt, r := connectOK(t)
	box := withFrame(t, tt, r, 200, 100)
	p := box.Center()
	count := func() (n int) {
		for _, e := range r.events() {
			if e.scroll {
				n++
			}
		}
		return
	}
	tt.Wheel(p, 0, 0.4, true, 0)
	tt.Frame()
	if count() != 0 {
		t.Fatal("0.4 不应发送")
	}
	tt.Wheel(p, 0, 0.4, true, 0)
	tt.Wheel(p, 0, 0.4, true, 0) // 累计 1.2，发 1，余 0.2
	until(t, tt, "滚轮事件", func() bool { return count() >= 1 })
	for _, e := range r.events() {
		if e.scroll && (e.dy != 1 || e.dx != 0) {
			t.Fatalf("滚轮 %+v，期望 dy=1", e)
		}
	}
}

func TestNoScrollWhenUnsupported(t *testing.T) {
	tt, r := connectOK(t)
	r.noScr = true
	box := withFrame(t, tt, r, 200, 100)
	tt.Wheel(box.Center(), 0, 1, false, 0)
	tt.Frame()
	for _, e := range r.events() {
		if e.scroll {
			t.Fatalf("不应发送滚轮：%+v", e)
		}
	}
}

func TestClickBeforeFirstFrameIgnored(t *testing.T) {
	tt, r := connectOK(t)
	box, ok := tt.Find("远程画面")
	if !ok {
		t.Fatal("找不到画面元素")
	}
	p := box.Center()
	tt.PressButton(p, 0, 1)
	tt.ReleaseButton(p, 0)
	tt.Wheel(p, 0, 1, false, 0)
	tt.Frame()
	if e := r.events(); len(e) != 0 {
		t.Fatalf("没有帧时不应发送：%+v", e)
	}
}

// 键盘测试用 tt.CodeDown 和 tt.CodeUp：它们按物理位置（KeyEvent.Code）发键。
// tt.Key、KeyPress、KeyRepeat、KeyRelease 只设置 Key 和 Physical，不设置 Code，
// 在真实 Windows 后端里 Code 是由扫描码填充的，所以这里不能用前几个。

// waitKeys 反复运行帧，直到假 Remote 收到 n 个键盘调用。
func waitKeys(t *testing.T, tt *appTester, r *fakeRemote, n int) []keyCall {
	t.Helper()
	until(t, tt, "发送键盘事件", func() bool { return len(r.keyCalls()) >= n })
	return r.keyCalls()
}

// settleKeys 让发送 goroutine 有机会发完已入队的事件，再返回已发送的键盘调用。
func settleKeys(tt *appTester, r *fakeRemote) []keyCall {
	for i := 0; i < 2000; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	return r.keyCalls()
}

func sameKeys(got, want []keyCall) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func checkKeys(t *testing.T, got, want []keyCall) {
	t.Helper()
	if !sameKeys(got, want) {
		t.Fatalf("键盘调用 %#v，期望 %#v", got, want)
	}
}

func TestKeyboardFocusAfterFrame(t *testing.T) {
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	if !tt.Focused("远程画面") {
		t.Fatal("画面元素应获得焦点")
	}
	// 点击画面后焦点仍在它上面。
	box, _ := tt.Find("远程画面")
	tt.PressButton(box.Center(), 0, 1)
	tt.ReleaseButton(box.Center(), 0)
	if !tt.Focused("远程画面") {
		t.Fatal("点击后焦点应留在画面元素上")
	}
	if active, _ := tt.TextInputActive(); active {
		t.Fatal("画面元素不应是文本输入元素")
	}
}

func TestKeyPressAndRelease(t *testing.T) {
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	tt.CodeDown(0, ui.CodeKeyA)
	tt.CodeUp(0, ui.CodeKeyA)
	checkKeys(t, waitKeys(t, tt, r, 2), []keyCall{{0x61, true}, {0x61, false}})
}

func TestShiftSendsShiftedKeysym(t *testing.T) {
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	tt.CodeDown(ui.Shift, ui.CodeShiftLeft)
	tt.CodeDown(ui.Shift, ui.CodeKeyA)
	checkKeys(t, waitKeys(t, tt, r, 2), []keyCall{{0xffe1, true}, {0x41, true}})
	// 先松 Shift 再松 A，A 的抬起仍与按下一致。
	tt.CodeUp(0, ui.CodeShiftLeft)
	tt.CodeUp(0, ui.CodeKeyA)
	checkKeys(t, waitKeys(t, tt, r, 4), []keyCall{{0xffe1, true}, {0x41, true}, {0xffe1, false}, {0x41, false}})
}

func TestShiftDigit(t *testing.T) {
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	tt.CodeDown(ui.Shift, ui.CodeShiftRight)
	tt.CodeDown(ui.Shift, ui.CodeDigit1)
	checkKeys(t, waitKeys(t, tt, r, 2), []keyCall{{0xffe2, true}, {0x21, true}})
}

func TestNoShiftStaysLower(t *testing.T) {
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	tt.CodeDown(0, ui.CodeKeyA)
	checkKeys(t, waitKeys(t, tt, r, 1), []keyCall{{0x61, true}})
}

func TestCtrlCByPreset(t *testing.T) {
	ctrlC := func(tt *appTester) {
		tt.CodeDown(ui.Ctrl, ui.CodeControlLeft)
		tt.CodeDown(ui.Ctrl, ui.CodeKeyC)
		tt.CodeUp(ui.Ctrl, ui.CodeKeyC)
		tt.CodeUp(0, ui.CodeControlLeft)
	}
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	ctrlC(tt)
	checkKeys(t, waitKeys(t, tt, r, 4), []keyCall{{0xffe3, true}, {0x63, true}, {0x63, false}, {0xffe3, false}})

	clickPreset(t, tt, "Mac 键位")
	if !tt.HasExactText("Ctrl→⌘") {
		t.Fatalf("按钮应显示 Ctrl→⌘，文字：%q", tt.Texts())
	}
	if !tt.Focused("远程画面") {
		t.Fatal("切换预设后焦点应回到画面")
	}
	ctrlC(tt)
	got := waitKeys(t, tt, r, 8)
	checkKeys(t, got[4:], []keyCall{{0xffeb, true}, {0x63, true}, {0x63, false}, {0xffeb, false}})
}

func TestAltLeftIsMeta(t *testing.T) {
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	clickPreset(t, tt, "Mac 键位")
	tt.CodeDown(ui.Alt, ui.CodeAltLeft)
	tt.CodeUp(0, ui.CodeAltLeft)
	checkKeys(t, waitKeys(t, tt, r, 2), []keyCall{{0xffe7, true}, {0xffe7, false}})
}

func TestKeyRepeatReleasesThenPresses(t *testing.T) {
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	tt.CodeDown(0, ui.CodeKeyA)
	// 自动重复在 Windows 上是同一个键再次按下，已在表里。
	tt.CodeDown(0, ui.CodeKeyA)
	tt.CodeUp(0, ui.CodeKeyA)
	checkKeys(t, waitKeys(t, tt, r, 4), []keyCall{{0x61, true}, {0x61, false}, {0x61, true}, {0x61, false}})
}

func TestTabAndArrowsTaken(t *testing.T) {
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	for _, tc := range []struct {
		code   ui.KeyCode
		keysym uint32
	}{{ui.CodeTab, 0xff09}, {ui.CodeArrowLeft, 0xff51}, {ui.CodeArrowUp, 0xff52}} {
		if !tt.CodeDown(0, tc.code) {
			t.Fatalf("按键 %#x 应被画面拿走", tc.code)
		}
		tt.CodeUp(0, tc.code)
		if !tt.Focused("远程画面") {
			t.Fatalf("按键 %#x 后焦点离开了画面", tc.code)
		}
		_ = tc.keysym
	}
	want := []keyCall{{0xff09, true}, {0xff09, false}, {0xff51, true}, {0xff51, false}, {0xff52, true}, {0xff52, false}}
	checkKeys(t, waitKeys(t, tt, r, 6), want)
}

func TestWindowBlurReleasesAll(t *testing.T) {
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	tt.CodeDown(ui.Shift, ui.CodeShiftLeft)
	tt.CodeDown(ui.Shift, ui.CodeKeyA)
	tt.SetFocused(false)
	checkKeys(t, waitKeys(t, tt, r, 4), []keyCall{{0xffe1, true}, {0x41, true}, {0x41, false}, {0xffe1, false}})
	// 窗口回来后平台补发的抬起不再重复发送。
	tt.SetFocused(true)
	tt.CodeUp(0, ui.CodeKeyA)
	tt.CodeUp(0, ui.CodeShiftLeft)
	checkKeys(t, settleKeys(tt, r), []keyCall{{0xffe1, true}, {0x41, true}, {0x41, false}, {0xffe1, false}})
}

func TestPresetSwitchReleasesHeldModifier(t *testing.T) {
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	tt.CodeDown(ui.Ctrl, ui.CodeControlLeft)
	clickPreset(t, tt, "Mac 键位")
	checkKeys(t, waitKeys(t, tt, r, 2), []keyCall{{0xffe3, true}, {0xffe3, false}})
	tt.CodeUp(0, ui.CodeControlLeft)
	checkKeys(t, settleKeys(tt, r), []keyCall{{0xffe3, true}, {0xffe3, false}})
}

func TestKeyBeforeFirstFrameIgnored(t *testing.T) {
	tt, r := connectOK(t)
	tt.CodeDown(0, ui.CodeKeyA)
	tt.CodeUp(0, ui.CodeKeyA)
	if k := settleKeys(tt, r); len(k) != 0 {
		t.Fatalf("没有帧时不应发送：%+v", k)
	}
}

func TestWindowInactiveReleasesAll(t *testing.T) {
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	tt.CodeDown(0, ui.CodeKeyA)
	tt.SetWindowActive(false)
	checkKeys(t, waitKeys(t, tt, r, 2), []keyCall{{0x61, true}, {0x61, false}})
}

// 菜单项的勾选状态，按标签。
func menuChecked(t *testing.T, tt *appTester) map[string]bool {
	t.Helper()
	m := tt.SystemMenu()
	if m == nil {
		t.Fatal("菜单未打开")
	}
	out := map[string]bool{}
	for _, it := range m.Items {
		out[it.Label] = it.Checked
	}
	return out
}

func TestSessionSpeedAndToggles(t *testing.T) {
	tt, remote := connectOK(t)
	defer tt.Close()
	check := func(want string) {
		t.Helper()
		if !tt.HasExactText(want) {
			t.Fatalf("期望顶栏 %q，实际：%q", want, tt.Texts())
		}
	}
	nextTick := func() {
		t.Helper()
		remaining, ok := tt.NextTimer()
		if !ok || tt.Timers() != 1 {
			t.Fatalf("期望一个统计定时器，实际：%d", tt.Timers())
		}
		tt.Advance(remaining)
	}
	var total uint64
	add := func(n uint64) { total += n; remote.setBytes(total, true) }
	// 会话开始时假 Remote 的计数为 0（基准），之后才开始提供统计。
	tt.Advance(900 * time.Millisecond) // 与 TestSessionStats 一致，先越过初始的其它定时器
	add(500)
	nextTick()
	check("mac.local 8×6 · 0 帧/秒 · 延迟 -- · 网速 500 B/s · 时长 00:01 · 内存 12.5 MB")
	add(1536)
	nextTick()
	check("mac.local 8×6 · 0 帧/秒 · 延迟 -- · 网速 1.5 KB/s · 时长 00:02 · 内存 12.5 MB")
	add(3 * 1024 * 1024)
	nextTick()
	check("mac.local 8×6 · 0 帧/秒 · 延迟 -- · 网速 3.0 MB/s · 时长 00:03 · 内存 12.5 MB")
	nextTick()
	check("mac.local 8×6 · 0 帧/秒 · 延迟 -- · 网速 0 B/s · 时长 00:04 · 内存 12.5 MB")

	const mem = " · 内存 12.5 MB"
	toggle := func(label string, wantChecked map[string]bool) {
		t.Helper()
		if err := tt.Click("状态"); err != nil {
			t.Fatal(err)
		}
		got := menuChecked(t, tt)
		for k, v := range wantChecked {
			if got[k] != v {
				t.Fatalf("菜单勾选 %q = %v，期望 %v（全部：%v）", k, got[k], v, got)
			}
		}
		if err := tt.ChooseMenuItem(label); err != nil {
			t.Fatal(err)
		}
		if !tt.Focused("远程画面") {
			t.Fatal("切换后画面应有焦点")
		}
	}
	toggle("帧率", map[string]bool{"帧率": true, "延迟": true, "网速": true, "时长": true, "内存": true})
	check("mac.local 8×6 · 延迟 -- · 网速 0 B/s · 时长 00:04" + mem)
	toggle("延迟", map[string]bool{"帧率": false, "延迟": true, "网速": true})
	toggle("网速", map[string]bool{"帧率": false, "延迟": false, "网速": true})
	check("mac.local 8×6 · 时长 00:04" + mem)
	toggle("网速", map[string]bool{"帧率": false, "延迟": false, "网速": false})
	check("mac.local 8×6 · 网速 0 B/s · 时长 00:04" + mem)

	if err := tt.Click("断开"); err != nil {
		t.Fatal(err)
	}
	if count := tt.Timers(); count != 0 {
		t.Fatalf("断开后仍有 %d 个定时器", count)
	}
}

func TestStatsTogglesSurviveReconnect(t *testing.T) {
	tt, dialed, reply := setup(t)
	defer tt.Close()
	connect := func() *fakeRemote {
		t.Helper()
		r, _ := connectCard(t, tt, dialed, reply, "mac.local")
		return r
	}
	connect()
	if err := tt.Click("状态"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("帧率"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("断开"); err != nil {
		t.Fatal(err)
	}
	connect()
	tt.Advance(time.Second)
	if !tt.HasExactText("mac.local 8×6 · 延迟 -- · 网速 -- · 时长 00:01 · 内存 12.5 MB") || tt.HasText("帧/秒") {
		t.Fatalf("开关应保持，实际：%q", tt.Texts())
	}
}

func ptr(s string) *string { return &s }

// connectClip 先设本地剪贴板为 clip 再连接。
func connectClip(t *testing.T, clip string) (*appTester, *fakeRemote) {
	t.Helper()
	tt, dialed, reply := setup(t)
	tt.SetClipboard(clip)
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	return tt, r
}

func waitClips(t *testing.T, tt *appTester, r *fakeRemote, want ...string) {
	t.Helper()
	until(t, tt, "剪贴板发送", func() bool { return len(r.sentContents()) >= len(want) })
	if got := r.sentClips(t); !slices.Equal(got, want) {
		t.Fatalf("发出的剪贴板 = %q，期望 %q", got, want)
	}
}

// reactivate 让窗口失活再激活。
func reactivate(tt *appTester) {
	tt.SetWindowActive(false)
	tt.SetWindowActive(true)
}

// syncPoint 发出一条一定会发送的文本并等它到达，证明之前的请求都已处理。
func syncPoint(t *testing.T, tt *appTester, r *fakeRemote, text string, want []string) {
	t.Helper()
	tt.SetWindowActive(false)
	tt.SetClipboard(text)
	tt.SetWindowActive(true)
	waitClips(t, tt, r, append(want, text)...)
}

func TestClipboardMacToLocal(t *testing.T) {
	tt, r := connectClip(t, "")
	defer tt.Close()
	sendUpdate(tt, r, session.Update{MiscStatus: []uint16{2}})
	if r.fetchCount() != 1 {
		t.Fatalf("fetch 次数 = %d，期望 1", r.fetchCount())
	}
	sendUpdate(tt, r, session.Update{Pasteboard: ptr("来自 Mac\n第二行")})
	if got := tt.Clipboard(); got != "来自 Mac\n第二行" {
		t.Fatalf("本地剪贴板 = %q", got)
	}
	syncPoint(t, tt, r, "同步点", nil) // 之前没有任何发送
}

func TestClipboardLocalToMacAtStart(t *testing.T) {
	tt, r := connectClip(t, "本地文本")
	defer tt.Close()
	waitClips(t, tt, r, "本地文本")
	syncPoint(t, tt, r, "同步点", []string{"本地文本"})
}

func TestClipboardReactivate(t *testing.T) {
	tt, r := connectClip(t, "")
	defer tt.Close()
	tt.SetWindowActive(false)
	tt.SetClipboard("新的")
	tt.SetWindowActive(true)
	waitClips(t, tt, r, "新的")
	reactivate(tt) // 没变，不再发送
	syncPoint(t, tt, r, "同步点", []string{"新的"})
}

func TestClipboardLoop(t *testing.T) {
	tt, r := connectClip(t, "A")
	defer tt.Close()
	waitClips(t, tt, r, "A")
	// 窗口保持激活，改本地剪贴板不会触发推送；Mac 回同样的 "A" 时不应写本地。
	tt.SetClipboard("别的")
	sendUpdate(tt, r, session.Update{Pasteboard: ptr("A")})
	if got := tt.Clipboard(); got != "别的" {
		t.Fatalf("相同文本不应写本地，剪贴板 = %q", got)
	}
	// Mac 发来 "B" 写入本地，再激活不回发。
	sendUpdate(tt, r, session.Update{Pasteboard: ptr("B")})
	if got := tt.Clipboard(); got != "B" {
		t.Fatalf("本地剪贴板 = %q", got)
	}
	reactivate(tt)
	syncPoint(t, tt, r, "同步点", []string{"A"})
}

func TestClipboardCRLF(t *testing.T) {
	tt, r := connectClip(t, "")
	defer tt.Close()
	sendUpdate(tt, r, session.Update{Pasteboard: ptr("x\r\ny")})
	if got := tt.Clipboard(); got != "x\r\ny" {
		t.Fatalf("本地剪贴板 = %q", got)
	}
	tt.SetClipboard("x\ny")
	reactivate(tt)
	syncPoint(t, tt, r, "同步点", nil)
}

func TestClipboardEmpty(t *testing.T) {
	tt, r := connectClip(t, "")
	defer tt.Close()
	tt.SetClipboard("原值")
	sendUpdate(tt, r, session.Update{Pasteboard: ptr("")})
	if got := tt.Clipboard(); got != "原值" {
		t.Fatalf("空串不应写本地，剪贴板 = %q", got)
	}
	tt.SetClipboard("")
	reactivate(tt)
	syncPoint(t, tt, r, "同步点", nil)
}

func TestClipboardTooLarge(t *testing.T) {
	tt, r := connectClip(t, "")
	defer tt.Close()
	tt.SetClipboard("原值")
	sendUpdate(tt, r, session.Update{PasteboardTooLarge: true})
	if got := tt.Clipboard(); got != "原值" || !tt.HasExactText("断开") {
		t.Fatalf("剪贴板 = %q，会话应保持；文字：%q", got, tt.Texts())
	}
}

func TestClipboardDisconnect(t *testing.T) {
	tt, r := connectClip(t, "")
	defer tt.Close()
	tt.Advance(time.Second) // 与统计测试一致：先让连接时的一次性定时器触发
	if err := tt.Click("断开"); err != nil {
		t.Fatal(err)
	}
	if count := tt.Timers(); count != 0 {
		t.Fatalf("断开后仍有 %d 个定时器", count)
	}
	tt.SetClipboard("断开后")
	reactivate(tt)
	for i := 0; i < 2000; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if got := r.sentClips(t); len(got) != 0 {
		t.Fatalf("断开后不应再发送，实际：%q", got)
	}
}

// hookFake 记录 App 安装的钩子回调。
type hookFake struct {
	onKey      func(winhook.Event) (uint16, bool)
	installs   int
	uninstalls int
}

func (h *hookFake) install(t *testing.T, foreground bool) {
	oldInstall, oldFg := installSystemKeys, ourWindowForeground
	installSystemKeys = func(onKey func(winhook.Event) (uint16, bool)) (func(), error) {
		h.onKey = onKey
		h.installs++
		return func() { h.uninstalls++ }, nil
	}
	ourWindowForeground = func(uintptr) bool { return foreground }
	t.Cleanup(func() { installSystemKeys, ourWindowForeground = oldInstall, oldFg })
}

func toggleSystemKeys(t *testing.T, tt *appTester) {
	t.Helper()
	if err := tt.Click("输入"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("转发 Win、Alt+Tab 等"); err != nil {
		t.Fatal(err)
	}
}

func TestSystemKeysForwardWinAndRelease(t *testing.T) {
	var h hookFake
	h.install(t, true)
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	if h.onKey == nil {
		t.Fatal("进入会话应安装钩子")
	}
	if u, ok := h.onKey(winhook.Event{VK: 0x5B, Down: true}); !ok || u != 0xE3 {
		t.Fatalf("Win 按下应被吞：%#x %v", u, ok)
	}
	checkKeys(t, waitKeys(t, tt, r, 1), []keyCall{{0xffe7, true}})
	if _, ok := h.onKey(winhook.Event{VK: 0x5B}); !ok {
		t.Fatal("Win 抬起应被吞")
	}
	checkKeys(t, waitKeys(t, tt, r, 2), []keyCall{{0xffe7, true}, {0xffe7, false}})
	// 表已清空，失焦不再补发。
	tt.SetFocused(false)
	checkKeys(t, settleKeys(tt, r), []keyCall{{0xffe7, true}, {0xffe7, false}})
}

func TestSystemKeysShiftCombo(t *testing.T) {
	var h hookFake
	h.install(t, true)
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	tt.CodeDown(ui.Shift, ui.CodeShiftLeft)
	// Win 键走钩子路径，Shift 已按下时 Win 本身不变；再用 hookKey 验证字符键。
	if _, ok := h.onKey(winhook.Event{VK: 0x5B, Down: true}); !ok {
		t.Fatal("Win 按下应被吞")
	}
	checkKeys(t, waitKeys(t, tt, r, 2), []keyCall{{0xffe1, true}, {0xffe7, true}})
}

func TestSystemKeysBlurReleasesHeld(t *testing.T) {
	var h hookFake
	h.install(t, true)
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	h.onKey(winhook.Event{VK: 0x09, Down: true, Alt: true})
	tt.SetFocused(false)
	checkKeys(t, waitKeys(t, tt, r, 2), []keyCall{{0xff09, true}, {0xff09, false}})
}

func TestSystemKeysOffPassesThrough(t *testing.T) {
	var h hookFake
	h.install(t, true)
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	toggleSystemKeys(t, tt)
	if h.uninstalls != 1 {
		t.Fatalf("关闭应卸载钩子，卸载 %d 次", h.uninstalls)
	}
	if _, ok := h.onKey(winhook.Event{VK: 0x09, Down: true, Alt: true}); ok {
		t.Fatal("开关关闭时不应吞")
	}
	if k := settleKeys(tt, r); len(k) != 0 {
		t.Fatalf("不应发送：%+v", k)
	}
}

func TestSystemKeysNotFocused(t *testing.T) {
	var h hookFake
	h.install(t, true)
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	if err := tt.Focus("断开"); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.onKey(winhook.Event{VK: 0x5B, Down: true}); ok {
		t.Fatal("画面没有焦点时不应吞")
	}
	if k := settleKeys(tt, r); len(k) != 0 {
		t.Fatalf("不应发送：%+v", k)
	}
}

func TestSystemKeysWindowInactive(t *testing.T) {
	var h hookFake
	h.install(t, true)
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	tt.SetWindowActive(false)
	if _, ok := h.onKey(winhook.Event{VK: 0x5B, Down: true}); ok {
		t.Fatal("窗口不激活时不应吞")
	}
	if k := settleKeys(tt, r); len(k) != 0 {
		t.Fatalf("不应发送：%+v", k)
	}
}

func TestSystemKeysNotForeground(t *testing.T) {
	var h hookFake
	h.install(t, false)
	tt, r := connectOK(t)
	withFrame(t, tt, r, 200, 100)
	if _, ok := h.onKey(winhook.Event{VK: 0x5B, Down: true}); ok {
		t.Fatal("本窗口不在前台时不应吞")
	}
}

func TestSystemKeysPersistAcrossReconnect(t *testing.T) {
	var h hookFake
	h.install(t, true)
	tt, dialed, reply := setup(t)
	connect := func() *fakeRemote {
		r, _ := connectCard(t, tt, dialed, reply, "mac.local")
		withFrame(t, tt, r, 200, 100)
		return r
	}
	connect()
	clickPreset(t, tt, "Mac 键位")
	toggleSystemKeys(t, tt)
	if err := tt.Click("断开"); err != nil {
		t.Fatal(err)
	}
	r := connect()
	// 预设会保存：重连后仍是 Ctrl→⌘，系统键按保存的开关恢复；切回 Mac 键位再检查 Win 键映射。
	if !tt.HasExactText("Ctrl→⌘") {
		t.Fatalf("重连后应保持 Ctrl→⌘：%q", tt.Texts())
	}
	clickPreset(t, tt, "Ctrl→⌘")
	if _, ok := h.onKey(winhook.Event{VK: 0x5B, Down: true}); !ok {
		t.Fatal("重连后应继续吞")
	}
	checkKeys(t, waitKeys(t, tt, r, 1), []keyCall{{0xffe7, true}})
	if h.installs != 2 || !keysChecked(t, tt) {
		t.Fatal("重连后开关应保持打开")
	}
}

// 画质在编辑对话框里选，设备的 Adaptive 字段传给拨号；断开后再连仍然有效。
func TestAdaptiveQualityFromProfile(t *testing.T) {
	tt, dialed, reply := setup(t)
	menuPick(t, tt, "mac.local", "配置…")
	if err := tt.Click("Adaptive"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatal(err)
	}
	_, got := connectCard(t, tt, dialed, reply, "mac.local")
	if !got.adaptive {
		t.Fatalf("选 Adaptive 后应传 Adaptive，实际 %+v", got)
	}
	if err := tt.Click("断开"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "设备页", func() bool { return tt.HasExactText("保存的设备") })
	_, got = connectCard(t, tt, dialed, reply, "mac.local")
	if !got.adaptive {
		t.Fatalf("断开后选择应保持，实际 %+v", got)
	}
}

// waitScales 等发送 goroutine 把调用累计到 n 条，返回全部记录。
func waitScales(t *testing.T, tt *appTester, r *fakeRemote, n int) []float64 {
	t.Helper()
	until(t, tt, fmt.Sprintf("收到 %d 条缩放请求", n), func() bool { return len(r.scaleCalls()) >= n })
	return r.scaleCalls()
}

func chooseScale(t *testing.T, tt *appTester, label string, want map[string]bool) {
	t.Helper()
	if err := tt.Click("缩放"); err != nil {
		t.Fatal(err)
	}
	got := menuChecked(t, tt)
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("菜单勾选 %q = %v，期望 %v（全部：%v）", k, got[k], v, got)
		}
	}
	if err := tt.ChooseMenuItem(label); err != nil {
		t.Fatal(err)
	}
	if !tt.Focused("远程画面") {
		t.Fatal("选择后画面应有焦点")
	}
}

func TestScaleFixedChoices(t *testing.T) {
	tt, r := connectOK(t)
	defer tt.Close()
	withFrame(t, tt, r, 1000, 800)
	chooseScale(t, tt, "50%", map[string]bool{"100%": true, "75%": false, "50%": false, "适应窗口": false})
	// 默认 100% 时不发请求：第一条就是 0.5，说明之前没有任何调用。
	if got := waitScales(t, tt, r, 1); !slices.Equal(got, []float64{0.5}) {
		t.Fatalf("缩放请求 = %v，期望 [0.5]", got)
	}
	chooseScale(t, tt, "75%", map[string]bool{"100%": false, "75%": false, "50%": true, "适应窗口": false})
	waitScales(t, tt, r, 2)
	chooseScale(t, tt, "100%", map[string]bool{"75%": true, "50%": false})
	if got := waitScales(t, tt, r, 3); !slices.Equal(got, []float64{0.5, 0.75, 1}) {
		t.Fatalf("缩放请求 = %v，期望 [0.5 0.75 1]", got)
	}
}

func TestScaleFitWindow(t *testing.T) {
	old := windowDPIScale
	dpi := 1.0
	windowDPIScale = func(uintptr) float64 { return dpi }
	defer func() { windowDPIScale = old }()
	tt, r := connectOK(t)
	defer tt.Close()
	withFrame(t, tt, r, 3000, 2400)
	// 期望值按元素实际尺寸现算：窗口的布局细节不应让测试变脆。
	want := func(rawW, rawH float64, dpi float64) float64 {
		box, ok := tt.Find("远程画面")
		if !ok {
			t.Fatal("找不到画面元素")
		}
		f := min(1, float64(box.W)*dpi/rawW, float64(box.H)*dpi/rawH)
		return math.Round(max(0.1, f)*100) / 100
	}
	w1 := want(3000, 2400, 1)
	if w1 >= 1 || w1 <= 0.1 {
		t.Fatalf("测试前提不成立：系数 %v 应在 (0.1,1) 内", w1)
	}
	chooseScale(t, tt, "适应窗口", nil)
	if got := waitScales(t, tt, r, 1); got[0] != w1 {
		t.Fatalf("缩放请求 = %v，期望 [%v]", got, w1)
	}

	// 连续两次 Resize，500 ms 内不发，只发最后一次。
	tt.Resize(900, 400)
	tt.Advance(300 * time.Millisecond)
	tt.Resize(900, 360)
	tt.Advance(300 * time.Millisecond)
	tt.Advance(100 * time.Millisecond)
	if n := len(r.scaleCalls()); n != 1 {
		t.Fatalf("防抖期内不应发送，实际 %d 条", n)
	}
	w2 := want(3000, 2400, 1)
	tt.Advance(200 * time.Millisecond)
	got := waitScales(t, tt, r, 2)
	if len(got) != 2 || got[1] != w2 || w2 == w1 {
		t.Fatalf("缩放请求 = %v，期望第二条为 %v（首条 %v）", got, w2, w1)
	}

	// Mac 回应：帧变为缩放后的尺寸，原始尺寸仍按 缩放后 / 系数 计算。
	sw, sh := int(math.Round(3000*w2)), int(math.Round(2400*w2))
	r.fb = image.NewRGBA(image.Rect(0, 0, sw, sh))
	sendUpdate(tt, r, session.Update{Resized: true, Rects: []image.Rectangle{r.fb.Rect},
		Layout: &session.Layout{Scale: w2, PixelWidth: sw, PixelHeight: sh, PointsWidth: 3000, PointsHeight: 2400}})
	tt.Resize(900, 280)
	tt.Advance(500 * time.Millisecond)
	w3 := want(float64(sw)/w2, float64(sh)/w2, 1)
	if want := (math.Round(float64(sw)/w2) / 3000); math.Abs(want-1) > 0.01 {
		t.Fatalf("原始宽还原有误：%v", want)
	}
	got = waitScales(t, tt, r, 3)
	if got[2] != w3 {
		t.Fatalf("缩放请求 = %v，期望第三条为 %v", got, w3)
	}

	// DPI 比例 2：系数按 2 倍计算，封顶 1。
	dpi = 2
	tt.Resize(900, 300)
	tt.Advance(500 * time.Millisecond)
	w4 := want(float64(sw)/w2, float64(sh)/w2, 2)
	got = waitScales(t, tt, r, 4)
	if got[3] != w4 {
		t.Fatalf("缩放请求 = %v，期望第四条为 %v", got, w4)
	}
	// Resize 之后、500 ms 到期之前断开：防抖定时器随会话取消，也不再发请求。
	tt.Resize(900, 260)
	tt.Advance(200 * time.Millisecond)
	if err := tt.Click("断开"); err != nil {
		t.Fatal(err)
	}
	if count := tt.Timers(); count != 0 {
		t.Fatalf("断开后仍有 %d 个定时器", count)
	}
	tt.Advance(time.Second)
	if n := len(r.scaleCalls()); n != 4 {
		t.Fatalf("断开后不应再发缩放请求，实际共 %d 条：%v", n, r.scaleCalls())
	}
}

func TestScaleSelectionSurvivesReconnect(t *testing.T) {
	tt, dialed, reply := setup(t)
	defer tt.Close()
	connect := func() *fakeRemote {
		t.Helper()
		r, _ := connectCard(t, tt, dialed, reply, "mac.local")
		return r
	}
	r := connect()
	withFrame(t, tt, r, 1000, 800)
	chooseScale(t, tt, "50%", nil)
	waitScales(t, tt, r, 1)
	if err := tt.Click("断开"); err != nil {
		t.Fatal(err)
	}
	r2 := connect()
	withFrame(t, tt, r2, 1000, 800)
	if got := waitScales(t, tt, r2, 1); !slices.Equal(got, []float64{0.5}) {
		t.Fatalf("重连后缩放请求 = %v，期望 [0.5]", got)
	}
}

// twoDisplays 是两块屏的布局：1440×900 主屏和 1280×800。
func twoDisplays(current uint32) *session.Layout {
	return &session.Layout{PointsWidth: 2720, PointsHeight: 900, PixelWidth: 2720, PixelHeight: 900, CurrentDisplay: current, Scale: 1,
		Displays: []session.Display{
			{ID: 1, Scale: 1, Points: image.Rect(0, 0, 1440, 900), Main: true},
			{ID: 4, Scale: 1, Points: image.Rect(1440, 0, 2720, 800)},
		}}
}

// displayItems 打开显示器菜单，返回项的标签和勾选状态（菜单保持打开）。
func displayItems(t *testing.T, tt *appTester) (labels []string, checked []bool) {
	t.Helper()
	if err := tt.Click("显示器"); err != nil {
		t.Fatal(err)
	}
	m := tt.SystemMenu()
	if m == nil {
		t.Fatal("菜单未打开")
	}
	for _, it := range m.Items {
		labels = append(labels, it.Label)
		checked = append(checked, it.Checked)
	}
	return
}

func TestDisplayMenuHiddenForOne(t *testing.T) {
	tt, r := connectOK(t)
	defer tt.Close()
	withFrame(t, tt, r, 1000, 800)
	l := twoDisplays(1)
	l.Displays = l.Displays[:1]
	sendUpdate(tt, r, session.Update{Layout: l})
	if tt.HasExactText("显示器") {
		t.Fatal("只有一块屏时不应显示按钮")
	}
}

func TestDisplayMenuMirrorCollapsed(t *testing.T) {
	tt, r := connectOK(t)
	defer tt.Close()
	withFrame(t, tt, r, 1000, 800)
	l := twoDisplays(1)
	l.Displays[0].Mirror = true
	l.Displays[1].Mirror = true
	l.Displays[1].Points = image.Rect(0, 0, 1280, 800)
	sendUpdate(tt, r, session.Update{Layout: l})
	if tt.HasExactText("显示器") {
		t.Fatal("镜像组只算一块屏，不应显示按钮")
	}
}

func TestDisplaySelect(t *testing.T) {
	tt, r := connectOK(t)
	defer tt.Close()
	withFrame(t, tt, r, 1000, 800)
	if tt.HasExactText("显示器") {
		t.Fatal("没有布局时不应显示按钮")
	}
	sendUpdate(tt, r, session.Update{Layout: twoDisplays(1)})
	labels, checked := displayItems(t, tt)
	if want := []string{"显示器 1（1440×900） · 主屏", "显示器 2（1280×800）", "全部显示器"}; !slices.Equal(labels, want) {
		t.Fatalf("菜单项 = %q，期望 %q", labels, want)
	}
	if want := []bool{true, false, false}; !slices.Equal(checked, want) {
		t.Fatalf("勾选 = %v，期望 %v", checked, want)
	}
	if err := tt.ChooseMenuItem("显示器 2（1280×800）"); err != nil {
		t.Fatal(err)
	}
	if !tt.Focused("远程画面") {
		t.Fatal("选择后画面应有焦点")
	}
	until(t, tt, "SetDisplay", func() bool { return len(r.displaySent()) >= 1 })
	if got := r.displaySent(); !slices.Equal(got, []displayCall{{false, 4}}) {
		t.Fatalf("SetDisplay = %v", got)
	}
	// Mac 还没回新布局：勾选不变。
	if _, checked = displayItems(t, tt); !slices.Equal(checked, []bool{true, false, false}) {
		t.Fatalf("布局回来之前勾选 = %v", checked)
	}
	if err := tt.ChooseMenuItem("显示器 2（1280×800）"); err != nil {
		t.Fatal(err)
	}
	// 等发送 goroutine 取走这一次，否则会被下一次选择覆盖。
	until(t, tt, "第二次 SetDisplay", func() bool { return len(r.displaySent()) >= 2 })
	sendUpdate(tt, r, session.Update{Layout: twoDisplays(4)})
	if _, checked = displayItems(t, tt); !slices.Equal(checked, []bool{false, true, false}) {
		t.Fatalf("布局回来后勾选 = %v", checked)
	}
	if err := tt.ChooseMenuItem("全部显示器"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "SetDisplay 全部", func() bool { return len(r.displaySent()) >= 3 })
	if got := r.displaySent(); !slices.Equal(got, []displayCall{{false, 4}, {false, 4}, {true, 0}}) {
		t.Fatalf("SetDisplay = %v", got)
	}
	sendUpdate(tt, r, session.Update{Layout: twoDisplays(0xffffffff)})
	if _, checked = displayItems(t, tt); !slices.Equal(checked, []bool{false, false, true}) {
		t.Fatalf("全部显示器后勾选 = %v", checked)
	}
	if err := tt.ChooseMenuItem("全部显示器"); err != nil {
		t.Fatal(err)
	}
}

// 选了适应窗口后换屏：新布局和新帧到达后重新计算并请求缩放。
func TestDisplaySwitchRefits(t *testing.T) {
	old := windowDPIScale
	windowDPIScale = func(uintptr) float64 { return 1 }
	defer func() { windowDPIScale = old }()
	tt, r := connectOK(t)
	defer tt.Close()
	withFrame(t, tt, r, 3000, 2400)
	sendUpdate(tt, r, session.Update{Layout: twoDisplays(1)})
	chooseScale(t, tt, "适应窗口", nil)
	got := waitScales(t, tt, r, 1)
	// 换到一块小屏：原始尺寸变成 400×300，比窗口小，系数封顶 1。
	r.fb = image.NewRGBA(image.Rect(0, 0, 400, 300))
	l := twoDisplays(4)
	l.Scale = got[0]
	l.PixelWidth, l.PixelHeight, l.PointsWidth, l.PointsHeight = 400, 300, 400, 300
	sendUpdate(tt, r, session.Update{Resized: true, Rects: []image.Rectangle{r.fb.Rect}, Layout: l})
	if !tt.HasText("400×300") {
		t.Fatalf("帧尺寸未更新：%q", tt.Texts())
	}
	until(t, tt, "换屏后重新请求缩放", func() bool { return len(r.scaleCalls()) >= 2 })
	if now := r.scaleCalls(); now[1] == got[0] {
		t.Fatalf("缩放请求 = %v，换屏后应重新计算", now)
	}
}

// ---- 设备列表、对话框、存储 ----

// addDevice 点 + 填表并保存。
func addDevice(t *testing.T, tt *appTester, name, host, user, pw string, savePw bool) {
	t.Helper()
	if err := tt.Click("添加设备"); err != nil {
		t.Fatal(err)
	}
	if name != "" {
		typeInto(t, tt, "名称", name)
	}
	typeInto(t, tt, "主机", host)
	typeInto(t, tt, "用户名", user)
	if pw != "" {
		typeInto(t, tt, "密码", pw)
	}
	if savePw {
		if err := tt.Click("保存密码"); err != nil {
			t.Fatal(err)
		}
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatal(err)
	}
}

func TestAddDeviceSavesWithoutPassword(t *testing.T) {
	st := newFakeStore()
	tt, _, _ := setupWith(t, st)
	addDevice(t, tt, "", "new.local", "bob", testPW, true)
	if !tt.HasExactText("new.local") || tt.HasExactText("还没有保存的设备，点 + 添加") {
		t.Fatalf("应出现卡片，实际：%q", tt.Texts())
	}
	d := untilSaved(t, tt, st, "保存设备", func(d profiles.Data) bool { return len(d.Profiles) == 1 })
	p := d.Profiles[0]
	if p.Host != "new.local" || p.User != "bob" || p.EffectivePort() != 5900 || !p.SavePassword || p.ID == "" {
		t.Fatalf("保存的设备 %+v", p)
	}
	raw, _ := json.Marshal(d)
	if strings.Contains(string(raw), testPW) {
		t.Fatalf("配置数据含密码：%s", raw)
	}
	until(t, tt, "保存密码", func() bool { return len(st.setCalls()) == 1 })
	if got := st.setCalls()[0]; got != (pwCall{p.ID, testPW}) {
		t.Fatalf("SetPassword = %+v", got)
	}
}

func TestAddDeviceNoSavePasswordNoSecret(t *testing.T) {
	st := newFakeStore()
	tt, _, _ := setupWith(t, st)
	addDevice(t, tt, "", "new.local", "bob", testPW, false)
	d := untilSaved(t, tt, st, "保存设备", func(d profiles.Data) bool { return len(d.Profiles) == 1 })
	if d.Profiles[0].SavePassword {
		t.Fatal("没勾选保存密码，SavePassword 应为假")
	}
	if !tt.HasExactText("无凭据") {
		t.Fatalf("应显示无凭据，实际：%q", tt.Texts())
	}
	for i := 0; i < 200; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if n := len(st.setCalls()); n != 0 {
		t.Fatalf("不应保存密码，SetPassword %d 次", n)
	}
}

func TestCardSecondLine(t *testing.T) {
	noPw := profiles.Profile{ID: "p2", Host: "b.local", User: "carol"}
	tt, _, _ := setupWith(t, newFakeStore(devProfile(), noPw))
	if !tt.HasExactText("alice") {
		t.Fatalf("有密码应显示用户名，实际：%q", tt.Texts())
	}
	if !tt.HasExactText("无凭据") || tt.HasExactText("carol") {
		t.Fatalf("无密码应显示无凭据而不是用户名，实际：%q", tt.Texts())
	}
}

func TestCardTitleUsesName(t *testing.T) {
	p := devProfile()
	p.Name = "办公室"
	tt, _, _ := setupWith(t, newFakeStore(p))
	if !tt.HasExactText("办公室") || tt.HasExactText("mac.local") {
		t.Fatalf("卡片应以名称为标题，实际：%q", tt.Texts())
	}
}

func TestSearchFilter(t *testing.T) {
	other := profiles.Profile{ID: "p2", Host: "other.example", User: "carol"}
	tt, _, _ := setupWith(t, newFakeStore(devProfile(), other))
	if !tt.HasExactText("mac.local") || !tt.HasExactText("other.example") {
		t.Fatalf("应有两张卡片，实际：%q", tt.Texts())
	}
	typeInto(t, tt, "搜索", "OTHER")
	if tt.HasExactText("mac.local") || !tt.HasExactText("other.example") {
		t.Fatalf("按主机过滤（不区分大小写）后只应剩 other，实际：%q", tt.Texts())
	}
	clearField(t, tt, "搜索")
	typeInto(t, tt, "搜索", "alice")
	if !tt.HasExactText("mac.local") || tt.HasExactText("other.example") {
		t.Fatalf("按用户名过滤后只应剩 mac.local，实际：%q", tt.Texts())
	}
}

func TestEditDialogSmallWindow(t *testing.T) {
	tt, _, _ := setupWith(t, newFakeStore(hpProfile()))
	defer tt.Close()
	menuPick(t, tt, "mac.local", "配置…")
	tt.Resize(440, 480)
	tt.Frame()
	save, ok := tt.Find("保存")
	if !ok || save.Y+save.H > 480 {
		t.Fatalf("保存按钮超出窗口：%+v", save)
	}
	tt.Scroll(ui.Point{X: 220, Y: 210}, 0, 600)
	if after, ok := tt.Find("保存"); !ok || after != save {
		t.Fatalf("滚动后保存按钮位置变了：%+v → %+v", save, after)
	}
	for _, label := range []string{"分辨率", "1920×1080", "保存"} {
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	if tt.HasExactText("配置设备") {
		t.Fatal("保存后应关闭对话框")
	}
}

func TestEditRename(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, _, _ := setupWith(t, st)
	menuPick(t, tt, "mac.local", "配置…")
	typeInto(t, tt, "名称", "书房")
	if err := tt.Click("保存"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasExactText("书房") || tt.HasExactText("mac.local") {
		t.Fatalf("标题应变为书房，实际：%q", tt.Texts())
	}
	untilSaved(t, tt, st, "保存名称", func(d profiles.Data) bool { return len(d.Profiles) == 1 && d.Profiles[0].Name == "书房" })
	for i := 0; i < 200; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if n := len(st.setCalls()); n != 0 {
		t.Fatalf("密码框留空不应调用 SetPassword，实际 %d 次", n)
	}
	if n := len(st.delCalls()); n != 0 {
		t.Fatalf("不应删除密码，实际 %d 次", n)
	}
}

func TestEditNewPasswordUpdatesSecret(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, _, _ := setupWith(t, st)
	menuPick(t, tt, "mac.local", "配置…")
	typeInto(t, tt, "密码", "other-pw")
	if err := tt.Click("保存"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "更新密码", func() bool { return len(st.setCalls()) == 1 })
	if got := st.setCalls()[0]; got != (pwCall{"dev1", "other-pw"}) {
		t.Fatalf("SetPassword = %+v", got)
	}
}

func TestEditUncheckSavePasswordDeletesSecret(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, _, _ := setupWith(t, st)
	menuPick(t, tt, "mac.local", "配置…")
	if err := tt.Click("保存密码"); err != nil { // 取消勾选
		t.Fatal(err)
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "删除密码", func() bool { return len(st.delCalls()) == 1 })
	if got := st.delCalls()[0]; got != "dev1" {
		t.Fatalf("DeletePassword(%q)", got)
	}
	untilSaved(t, tt, st, "SavePassword 变假", func(d profiles.Data) bool { return len(d.Profiles) == 1 && !d.Profiles[0].SavePassword })
	if !tt.HasExactText("无凭据") {
		t.Fatalf("应显示无凭据，实际：%q", tt.Texts())
	}
}

func TestEditCancelKeepsProfile(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, _, _ := setupWith(t, st)
	menuPick(t, tt, "mac.local", "配置…")
	typeInto(t, tt, "名称", "改了")
	if err := tt.Click("取消"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasExactText("mac.local") || tt.HasExactText("改了") {
		t.Fatalf("取消不应改动，实际：%q", tt.Texts())
	}
	if st.saveCount() != 0 {
		t.Fatal("取消不应保存")
	}
}

func TestDuplicate(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, _, _ := setupWith(t, st)
	menuPick(t, tt, "mac.local", "复制")
	if !tt.HasExactText("mac.local 副本") {
		t.Fatalf("应出现副本，实际：%q", tt.Texts())
	}
	if !tt.HasExactText("无凭据") {
		t.Fatalf("副本应无凭据，实际：%q", tt.Texts())
	}
	d := untilSaved(t, tt, st, "保存副本", func(d profiles.Data) bool { return len(d.Profiles) == 2 })
	if d.Profiles[0].ID == d.Profiles[1].ID || d.Profiles[1].SavePassword || !d.Profiles[1].LastUsed.IsZero() {
		t.Fatalf("副本数据 %+v", d.Profiles[1])
	}
	if n := len(st.setCalls()); n != 0 {
		t.Fatalf("复制不应复制密码，SetPassword %d 次", n)
	}
}

func TestDeleteConfirm(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, _, _ := setupWith(t, st)
	menuPick(t, tt, "mac.local", "删除…")
	if !tt.HasExactText("删除 mac.local？") {
		t.Fatalf("应弹确认框，实际：%q", tt.Texts())
	}
	if err := tt.Click("删除"); err != nil {
		t.Fatal(err)
	}
	if tt.HasExactText("alice") || !tt.HasExactText("还没有保存的设备，点 + 添加") {
		t.Fatalf("卡片应消失，实际：%q", tt.Texts())
	}
	until(t, tt, "删除密码", func() bool { return len(st.delCalls()) == 1 })
	if st.delCalls()[0] != "dev1" {
		t.Fatalf("DeletePassword(%q)", st.delCalls()[0])
	}
	untilSaved(t, tt, st, "保存空列表", func(d profiles.Data) bool { return len(d.Profiles) == 0 })
}

func TestDeleteCancel(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, _, _ := setupWith(t, st)
	menuPick(t, tt, "mac.local", "删除…")
	if err := tt.Click("取消"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasExactText("alice") || tt.HasText("删除 mac.local？") {
		t.Fatalf("取消后卡片应保留且确认框关闭，实际：%q", tt.Texts())
	}
	for i := 0; i < 200; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if n := len(st.delCalls()); n != 0 || st.saveCount() != 0 {
		t.Fatalf("取消不应删除或保存：del %d save %d", n, st.saveCount())
	}
}

// 没有保存密码的设备：连接时弹密码框，成功后才保存密码。
func TestAskPasswordSaveAfterSuccess(t *testing.T) {
	p := profiles.Profile{ID: "p2", Host: "b.local", User: "carol"}
	st := newFakeStore(p)
	tt, dialed, reply := setupWith(t, st)
	doubleClick(t, tt, "b.local")
	if !tt.HasExactText("输入密码") {
		t.Fatalf("应弹密码框，实际：%q", tt.Texts())
	}
	typeInto(t, tt, "密码", "typed-pw")
	if err := tt.Click("保存密码"); err != nil {
		t.Fatal(err)
	}
	r := newFakeRemote()
	reply <- func() (Remote, error) { return r, nil }
	if err := tt.Click("连接"); err != nil {
		t.Fatal(err)
	}
	if got := waitDial(t, tt, dialed); got != (dialCall{"b.local", "carol", "typed-pw", 5900, false, false, false, false, false}) {
		t.Fatalf("拨号参数 %+v", got)
	}
	until(t, tt, "会话视图", func() bool { return tt.HasExactText("断开") })
	until(t, tt, "保存密码", func() bool { return len(st.setCalls()) == 1 })
	if got := st.setCalls()[0]; got != (pwCall{"p2", "typed-pw"}) {
		t.Fatalf("SetPassword = %+v", got)
	}
	untilSaved(t, tt, st, "SavePassword 变真", func(d profiles.Data) bool { return len(d.Profiles) == 1 && d.Profiles[0].SavePassword })
	if err := tt.Click("断开"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "设备页", func() bool { return tt.HasExactText("保存的设备") })
	if tt.HasExactText("无凭据") || !tt.HasExactText("carol") {
		t.Fatalf("卡片不应再显示无凭据，实际：%q", tt.Texts())
	}
}

func TestAskPasswordFailureDoesNotSave(t *testing.T) {
	p := profiles.Profile{ID: "p2", Host: "b.local", User: "carol"}
	st := newFakeStore(p)
	tt, dialed, reply := setupWith(t, st)
	doubleClick(t, tt, "b.local")
	typeInto(t, tt, "密码", "typed-pw")
	if err := tt.Click("保存密码"); err != nil {
		t.Fatal(err)
	}
	reply <- func() (Remote, error) { return nil, errors.New("boom") }
	if err := tt.Click("连接"); err != nil {
		t.Fatal(err)
	}
	waitDial(t, tt, dialed)
	until(t, tt, "错误文字", func() bool { return tt.HasExactText("连接失败：b.local · boom") })
	for _, s := range tt.Texts() {
		if strings.Contains(s, "typed-pw") {
			t.Fatalf("页面文字含密码：%q", s)
		}
	}
	for i := 0; i < 200; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if n := len(st.setCalls()); n != 0 {
		t.Fatalf("连接失败不应保存密码，实际 %d 次", n)
	}
	if !tt.home.HasExactText("无凭据") {
		t.Fatalf("设备卡片仍应显示无凭据，实际：%q", tt.home.Texts())
	}
}

func TestAskPasswordCancel(t *testing.T) {
	p := profiles.Profile{ID: "p2", Host: "b.local", User: "carol"}
	tt, dialed, _ := setupWith(t, newFakeStore(p))
	doubleClick(t, tt, "b.local")
	if err := tt.Click("取消"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	select {
	case <-dialed:
		t.Fatal("取消不应拨号")
	default:
	}
	if tt.HasExactText("输入密码") {
		t.Fatal("取消后对话框应关闭")
	}
}

// 保存的密码取不到：弹密码框。
func TestSavedPasswordMissingAsks(t *testing.T) {
	for name, perr := range map[string]error{"无此密码": ErrNoPassword, "读取出错": errors.New("locked")} {
		t.Run(name, func(t *testing.T) {
			st := newFakeStore(devProfile())
			st.pwErr = perr
			tt, dialed, reply := setupWith(t, st)
			doubleClick(t, tt, "mac.local")
			until(t, tt, "密码框", func() bool { return tt.HasExactText("输入密码") })
			typeInto(t, tt, "密码", "again")
			r := newFakeRemote()
			reply <- func() (Remote, error) { return r, nil }
			if err := tt.Click("连接"); err != nil {
				t.Fatal(err)
			}
			if got := waitDial(t, tt, dialed); got.password != "again" {
				t.Fatalf("拨号参数 %+v", got)
			}
		})
	}
}

func TestLastUsedUpdatedAndSaved(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, dialed, reply := setupWith(t, st)
	connectCard(t, tt, dialed, reply, "mac.local")
	d := untilSaved(t, tt, st, "保存 LastUsed", func(d profiles.Data) bool { return len(d.Profiles) == 1 && !d.Profiles[0].LastUsed.IsZero() })
	if time.Since(d.Profiles[0].LastUsed) > time.Minute {
		t.Fatalf("LastUsed 不是刚刚：%v", d.Profiles[0].LastUsed)
	}
}

func TestScaleChangeSavedToProfile(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, dialed, reply := setupWith(t, st)
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	withFrame(t, tt, r, 1000, 800)
	chooseScale(t, tt, "50%", nil)
	untilSaved(t, tt, st, "保存缩放", func(d profiles.Data) bool { return len(d.Profiles) == 1 && d.Profiles[0].Scale == 2 })
}

func TestProfileScaleUsedOnConnect(t *testing.T) {
	p := devProfile()
	p.Scale = 2
	tt, dialed, reply := setupWith(t, newFakeStore(p))
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	withFrame(t, tt, r, 1000, 800)
	if got := waitScales(t, tt, r, 1); !slices.Equal(got, []float64{0.5}) {
		t.Fatalf("缩放请求 = %v，期望 [0.5]", got)
	}
}

func TestStatsTogglesSaved(t *testing.T) {
	var h hookFake
	h.install(t, true)
	st := newFakeStore(devProfile())
	st.data.Settings.ReverseScroll = true
	tt, dialed, reply := setupWith(t, st)
	connectCard(t, tt, dialed, reply, "mac.local")
	if err := tt.Click("状态"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("延迟"); err != nil {
		t.Fatal(err)
	}
	d := untilSaved(t, tt, st, "保存偏好", func(d profiles.Data) bool { return !d.Settings.ShowLatency })
	if !d.Settings.ShowFPS || !d.Settings.ShowSpeed || !d.Settings.SystemKeys || !d.Settings.ReverseScroll {
		t.Fatalf("偏好 %+v", d.Settings)
	}
}

func TestSettingsInitialFromStore(t *testing.T) {
	st := newFakeStore(devProfile())
	st.data.Settings = profiles.Settings{ShowFPS: false, ShowLatency: true}
	tt, dialed, reply := setupWith(t, st)
	connectCard(t, tt, dialed, reply, "mac.local")
	tt.Advance(time.Second)
	if !tt.HasExactText("mac.local 8×6 · 延迟 --") {
		t.Fatalf("应只显示延迟，实际：%q", tt.Texts())
	}
}

func TestSystemKeysToggleSavedAndRestored(t *testing.T) {
	var h hookFake
	h.install(t, true)
	st := newFakeStore(devProfile())
	tt, r := func() (*appTester, *fakeRemote) {
		tt, dialed, reply := setupWith(t, st)
		r, _ := connectCard(t, tt, dialed, reply, "mac.local")
		return tt, r
	}()
	withFrame(t, tt, r, 200, 100)
	clickPreset(t, tt, "Mac 键位")
	savedKeys(t, tt, st, false)
	toggleSystemKeys(t, tt)
	d := untilSaved(t, tt, st, "保存系统键", func(d profiles.Data) bool { return d.Settings.SystemKeys })
	if !d.Settings.ShowFPS {
		t.Fatalf("偏好 %+v", d.Settings)
	}
	tt.Close()

	// 用保存过的偏好启动新 App：启动时不装钩子，第一次进入会话时装。
	var h2 hookFake
	h2.install(t, true)
	st2 := newFakeStore(devProfile())
	last, _ := st.last()
	st2.data.Settings = last.Settings
	tt2, dialed2, reply2 := setupWith(t, st2)
	if h2.installs != 0 {
		t.Fatal("启动时不应安装钩子")
	}
	r2, _ := connectCard(t, tt2, dialed2, reply2, "mac.local")
	if h2.installs != 1 {
		t.Fatalf("进入会话后应安装钩子，实际 %d 次", h2.installs)
	}
	withFrame(t, tt2, r2, 200, 100)
	// 保存的预设是 Ctrl→⌘，新会话不自动开系统键，只按保存的开关设置。
	if !tt2.HasExactText("Ctrl→⌘") {
		t.Fatalf("新会话应恢复 Ctrl→⌘：%q", tt2.Texts())
	}
	if _, ok := h2.onKey(winhook.Event{VK: 0x5B, Down: true}); !ok {
		t.Fatal("恢复的偏好应让钩子生效")
	}
	if err := tt2.Click("输入"); err != nil {
		t.Fatal(err)
	}
	if !menuChecked(t, tt2)["转发 Win、Alt+Tab 等"] {
		t.Fatal("开关应显示为打开")
	}
}

func TestLoadErrorShowsMessageAndNeverSaves(t *testing.T) {
	st := newFakeStore()
	st.loadErr = errors.New("损坏")
	tt, _, _ := setupWith(t, st)
	if !tt.HasExactText("读取配置失败：损坏") {
		t.Fatalf("应显示读取配置失败，实际：%q", tt.Texts())
	}
	addDevice(t, tt, "", "new.local", "bob", "", false)
	if !tt.HasExactText("new.local") {
		t.Fatalf("仍可添加设备，实际：%q", tt.Texts())
	}
	menuPick(t, tt, "new.local", "复制")
	tt.Close() // 退出时的最后一次写出也不应发生
	if n := st.saveCount(); n != 0 {
		t.Fatalf("Load 失败后不应调用 Save，实际 %d 次", n)
	}
}

// 视图销毁时把最后一次未写出的数据写出去。
func TestCleanupFlushesLastSave(t *testing.T) {
	st := newFakeStore()
	tt, _, _ := setupWith(t, st)
	addDevice(t, tt, "", "new.local", "bob", "", false)
	tt.Close()
	d, ok := st.last()
	if !ok || len(d.Profiles) != 1 {
		t.Fatalf("退出前应写出最后的数据，实际 %+v %v", d, ok)
	}
}

func TestFormatDuration(t *testing.T) {
	for _, c := range []struct {
		d    time.Duration
		want string
	}{
		{0, "时长 00:00"},
		{999 * time.Millisecond, "时长 00:00"},
		{59 * time.Second, "时长 00:59"},
		{65 * time.Second, "时长 01:05"},
		{3599 * time.Second, "时长 59:59"},
		{3600 * time.Second, "时长 1:00:00"},
		{3723 * time.Second, "时长 1:02:03"},
		{36000 * time.Second, "时长 10:00:00"},
	} {
		if got := formatDuration(c.d); got != c.want {
			t.Errorf("formatDuration(%v) = %q，期望 %q", c.d, got, c.want)
		}
	}
}

func TestFormatMemory(t *testing.T) {
	for _, c := range []struct {
		n    uint64
		want string
	}{
		{0, "内存 0 B"},
		{1023, "内存 1023 B"},
		{1024, "内存 1.0 KB"},
		{1024*1024 - 1, "内存 1024.0 KB"},
		{1024 * 1024, "内存 1.0 MB"},
		{12*1024*1024 + 512*1024, "内存 12.5 MB"},
		{1024*1024*1024 - 1, "内存 1024.0 MB"},
		{1024 * 1024 * 1024, "内存 1.0 GB"},
	} {
		if got := formatMemory(c.n); got != c.want {
			t.Errorf("formatMemory(%d) = %q，期望 %q", c.n, got, c.want)
		}
	}
}

func TestSessionDurationAdvances(t *testing.T) {
	tt, _ := connectOK(t)
	defer tt.Close()
	// 统计定时器每秒触发一次，时长从 start 起按整秒计；Advance 会依次运行途中到期的定时器。
	for _, c := range []struct {
		step time.Duration
		want string
	}{
		{59 * time.Second, "时长 00:59"},
		{6 * time.Second, "时长 01:05"},
		{3658 * time.Second, "时长 1:02:03"},
	} {
		tt.Advance(c.step)
		if !tt.HasText(c.want) {
			t.Fatalf("期望含 %q，实际：%q", c.want, tt.Texts())
		}
	}
}

func TestDurationMemoryToggles(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, dialed, reply := setupWith(t, st)
	connectCard(t, tt, dialed, reply, "mac.local")
	tt.Advance(time.Second)
	if !tt.HasText("时长 00:01") || !tt.HasText("内存 12.5 MB") {
		t.Fatalf("默认应显示时长和内存，实际：%q", tt.Texts())
	}
	if err := tt.Click("状态"); err != nil {
		t.Fatal(err)
	}
	got := menuChecked(t, tt)
	if !got["时长"] || !got["内存"] {
		t.Fatalf("菜单勾选 %v", got)
	}
	if err := tt.ChooseMenuItem("时长"); err != nil {
		t.Fatal(err)
	}
	if tt.HasText("时长") || !tt.HasText("内存 12.5 MB") {
		t.Fatalf("隐藏时长后，实际：%q", tt.Texts())
	}
	d := untilSaved(t, tt, st, "保存时长", func(d profiles.Data) bool { return !d.Settings.ShowDuration })
	if !d.Settings.ShowMemory || !d.Settings.ShowFPS {
		t.Fatalf("偏好 %+v", d.Settings)
	}
	if err := tt.Click("状态"); err != nil {
		t.Fatal(err)
	}
	got = menuChecked(t, tt)
	if got["时长"] || !got["内存"] {
		t.Fatalf("菜单勾选 %v", got)
	}
	if err := tt.ChooseMenuItem("内存"); err != nil {
		t.Fatal(err)
	}
	if tt.HasText("内存") {
		t.Fatalf("隐藏内存后，实际：%q", tt.Texts())
	}
	d = untilSaved(t, tt, st, "保存内存", func(d profiles.Data) bool { return !d.Settings.ShowMemory })
	tt.Close()

	// 新 App 用保存的偏好启动：时长、内存都隐藏。
	st2 := newFakeStore(devProfile())
	st2.data.Settings = d.Settings
	tt2, dialed2, reply2 := setupWith(t, st2)
	connectCard(t, tt2, dialed2, reply2, "mac.local")
	tt2.Advance(time.Second)
	if !tt2.HasExactText("mac.local 8×6 · 0 帧/秒 · 延迟 -- · 网速 --") {
		t.Fatalf("实际：%q", tt2.Texts())
	}
}

// presetKeysSetup 连接并返回测试器和存储，用于预设与系统键联动的测试。
func presetKeysSetup(t *testing.T) (*appTester, *fakeStore, *fakeRemote) {
	t.Helper()
	st := newFakeStore(devProfile())
	tt, dialed, reply := setupWith(t, st)
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	withFrame(t, tt, r, 200, 100)
	return tt, st, r
}

func clickPreset(t *testing.T, tt *appTester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatal(err)
	}
}

// keysChecked 打开“输入”菜单读取系统键转发的勾选状态，再按 Escape 收起菜单。
func keysChecked(t *testing.T, tt *appTester) bool {
	t.Helper()
	if err := tt.Click("输入"); err != nil {
		t.Fatal(err)
	}
	on := menuChecked(t, tt)["转发 Win、Alt+Tab 等"]
	tt.Key(0, ui.KeyEscape)
	return on
}

func savedKeys(t *testing.T, tt *appTester, st *fakeStore, want bool) {
	t.Helper()
	untilSaved(t, tt, st, "保存系统键", func(d profiles.Data) bool { return d.Settings.SystemKeys == want })
}

func TestDefaultMacKeyboardEnablesSystemKeys(t *testing.T) {
	var h hookFake
	h.install(t, true)
	tt, st, r := presetKeysSetup(t)
	if !tt.HasExactText("Mac 键位") || h.installs != 1 {
		t.Fatalf("新会话应显示 Mac 键位并开启系统键，安装 %d 次", h.installs)
	}
	tt.CodeDown(ui.Ctrl, ui.CodeControlLeft)
	tt.CodeUp(0, ui.CodeControlLeft)
	checkKeys(t, waitKeys(t, tt, r, 2), []keyCall{{0xffe3, true}, {0xffe3, false}})
	if !keysChecked(t, tt) {
		t.Fatal("新会话的系统键应勾选")
	}
	savedKeys(t, tt, st, true)
	clickPreset(t, tt, "Mac 键位")
	if h.uninstalls != 1 || keysChecked(t, tt) {
		t.Fatalf("切到 Ctrl→⌘ 应恢复系统键关闭，卸载 %d 次", h.uninstalls)
	}
	savedKeys(t, tt, st, false)
}

func TestPresetMacKeysAutoOnAndRestoreOff(t *testing.T) {
	var h hookFake
	h.install(t, true)
	tt, st, _ := presetKeysSetup(t)
	clickPreset(t, tt, "Mac 键位")
	clickPreset(t, tt, "Ctrl→⌘")
	if h.installs != 2 || !keysChecked(t, tt) {
		t.Fatalf("切到 Mac 键位应开启系统键，安装 %d 次", h.installs)
	}
	savedKeys(t, tt, st, true)
	clickPreset(t, tt, "Mac 键位")
	if h.uninstalls != 2 || keysChecked(t, tt) {
		t.Fatalf("切回应关闭系统键，卸载 %d 次", h.uninstalls)
	}
	savedKeys(t, tt, st, false)
}

func TestPresetMacKeysStayOnWhenWasOn(t *testing.T) {
	var h hookFake
	h.install(t, true)
	tt, _, _ := presetKeysSetup(t)
	clickPreset(t, tt, "Mac 键位")
	toggleSystemKeys(t, tt)
	clickPreset(t, tt, "Ctrl→⌘")
	clickPreset(t, tt, "Mac 键位")
	if h.uninstalls != 1 || !keysChecked(t, tt) {
		t.Fatalf("原本开启应保持开启，卸载 %d 次", h.uninstalls)
	}
}

func TestPresetMacKeysManualOffKept(t *testing.T) {
	var h hookFake
	h.install(t, true)
	tt, _, _ := presetKeysSetup(t)
	toggleSystemKeys(t, tt) // 手动关闭
	clickPreset(t, tt, "Mac 键位")
	if keysChecked(t, tt) {
		t.Fatal("手动关闭后切回应保持关闭")
	}
}

func TestPresetMacKeysManualOnKept(t *testing.T) {
	var h hookFake
	h.install(t, true)
	tt, _, _ := presetKeysSetup(t)
	toggleSystemKeys(t, tt) // 关
	toggleSystemKeys(t, tt) // 开
	clickPreset(t, tt, "Mac 键位")
	if !keysChecked(t, tt) {
		t.Fatal("手动打开后切回应保持开启")
	}
}

func TestPresetMacKeysInstallFails(t *testing.T) {
	old := installSystemKeys
	installSystemKeys = func(func(winhook.Event) (uint16, bool)) (func(), error) {
		return nil, errors.New("失败")
	}
	t.Cleanup(func() { installSystemKeys = old })
	tt, _, _ := presetKeysSetup(t)
	if !tt.HasExactText("Mac 键位") {
		t.Fatalf("安装失败不应改变默认键位：%q", tt.Texts())
	}
	if keysChecked(t, tt) {
		t.Fatal("安装失败时开关应保持关闭")
	}
	clickPreset(t, tt, "Mac 键位")
}

// testPNG 生成一张 2×2 的 PNG，shade 不同则内容不同。
func testPNG(t *testing.T, shade uint8) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for i := 0; i < 4; i++ {
		img.Set(i%2, i/2, color.RGBA{R: shade, G: uint8(i * 60), B: 200, A: 255})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// pngData 构造本地剪贴板数据：text 非空时同时放文本。
func pngData(text string, img []byte) transfer.Data {
	reps := []transfer.Representation{transfer.Bytes(transfer.PNG, img)}
	if text != "" {
		reps = append(reps, transfer.Bytes(transfer.Text, []byte(text)))
	}
	return transfer.New(transfer.NewItem(reps...))
}

// localClipPNG 读 Tester 剪贴板里的 PNG，没有时返回 nil。
func localClipPNG(tt *appTester) []byte {
	b, err := tt.ClipboardData().Read(transfer.PNG)
	if err != nil {
		return nil
	}
	return b
}

// waitContents 等发出的内容达到 want 的数量并逐项比较。
func waitContents(t *testing.T, tt *appTester, r *fakeRemote, want ...session.PasteboardContent) {
	t.Helper()
	until(t, tt, "剪贴板发送", func() bool { return len(r.sentContents()) >= len(want) })
	got := r.sentContents()
	if len(got) != len(want) {
		t.Fatalf("发出 %d 条剪贴板，期望 %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Text != want[i].Text || !bytes.Equal(got[i].PNG, want[i].PNG) {
			t.Fatalf("第 %d 条剪贴板 = 文本 %q 图片 %d 字节，期望 文本 %q 图片 %d 字节",
				i, got[i].Text, len(got[i].PNG), want[i].Text, len(want[i].PNG))
		}
	}
}

// syncPointContents 发出一条一定会发送的文本，证明之前的请求都已处理，并核对全部发出内容。
func syncPointContents(t *testing.T, tt *appTester, r *fakeRemote, want ...session.PasteboardContent) {
	t.Helper()
	tt.SetWindowActive(false)
	tt.SetClipboard("同步点")
	tt.SetWindowActive(true)
	waitContents(t, tt, r, append(want, session.PasteboardContent{Text: "同步点"})...)
}

func TestClipboardMacToLocalPNGOnly(t *testing.T) {
	tt, r := connectClip(t, "")
	defer tt.Close()
	img := testPNG(t, 1)
	sendUpdate(tt, r, session.Update{PasteboardPNG: img})
	if got := localClipPNG(tt); !bytes.Equal(got, img) {
		t.Fatalf("本地剪贴板图片 = %d 字节，期望 %d", len(got), len(img))
	}
	if tt.Clipboard() != "" {
		t.Fatalf("仅图片不应有文本，实际 %q", tt.Clipboard())
	}
	syncPointContents(t, tt, r)
}

func TestClipboardMacToLocalTextAndPNG(t *testing.T) {
	tt, r := connectClip(t, "")
	defer tt.Close()
	img := testPNG(t, 2)
	sendUpdate(tt, r, session.Update{Pasteboard: ptr("文字"), PasteboardPNG: img})
	if got := localClipPNG(tt); !bytes.Equal(got, img) {
		t.Fatalf("本地剪贴板图片 = %d 字节，期望 %d", len(got), len(img))
	}
	if tt.Clipboard() != "文字" {
		t.Fatalf("本地剪贴板文本 = %q", tt.Clipboard())
	}
}

func TestClipboardMacToLocalTooLargeTextWithPNG(t *testing.T) {
	tt, r := connectClip(t, "")
	defer tt.Close()
	img := testPNG(t, 3)
	sendUpdate(tt, r, session.Update{Pasteboard: ptr("不该写入"), PasteboardTooLarge: true, PasteboardPNG: img})
	if got := localClipPNG(tt); !bytes.Equal(got, img) {
		t.Fatalf("本地剪贴板图片 = %d 字节，期望 %d", len(got), len(img))
	}
	if tt.Clipboard() != "" {
		t.Fatalf("超限文本不应写入，实际 %q", tt.Clipboard())
	}
}

func TestClipboardMacToLocalSamePNGSkipped(t *testing.T) {
	tt, r := connectClip(t, "")
	defer tt.Close()
	img := testPNG(t, 4)
	sendUpdate(tt, r, session.Update{PasteboardPNG: img})
	tt.SetClipboard("别的")
	sendUpdate(tt, r, session.Update{PasteboardPNG: img})
	if got := tt.Clipboard(); got != "别的" {
		t.Fatalf("相同图片不应重写，剪贴板 = %q", got)
	}
}

func TestClipboardLocalToMacPNG(t *testing.T) {
	tt, r := connectClip(t, "")
	defer tt.Close()
	img := testPNG(t, 5)
	tt.SetWindowActive(false)
	tt.SetClipboardData(pngData("", img))
	tt.SetWindowActive(true)
	waitContents(t, tt, r, session.PasteboardContent{PNG: img})
	reactivate(tt) // 没变，不再发送
	syncPointContents(t, tt, r, session.PasteboardContent{PNG: img})
}

func TestClipboardLocalToMacTextAndPNG(t *testing.T) {
	tt, r := connectClip(t, "")
	defer tt.Close()
	img := testPNG(t, 6)
	tt.SetWindowActive(false)
	tt.SetClipboardData(pngData("图文", img))
	tt.SetWindowActive(true)
	want := session.PasteboardContent{Text: "图文", PNG: img}
	waitContents(t, tt, r, want)
	reactivate(tt)
	syncPointContents(t, tt, r, want)
}

func TestClipboardLocalToMacBadPNGDropped(t *testing.T) {
	tt, r := connectClip(t, "")
	defer tt.Close()
	// 非 PNG 数据：只发文本。
	tt.SetWindowActive(false)
	tt.SetClipboardData(pngData("只要文本", []byte("不是图片")))
	tt.SetWindowActive(true)
	waitContents(t, tt, r, session.PasteboardContent{Text: "只要文本"})
	// 超过上限的图片：丢弃，只发文本。
	big := append([]byte(pngSignature), make([]byte, maxClipPNG)...)
	tt.SetWindowActive(false)
	tt.SetClipboardData(pngData("大图文本", big))
	tt.SetWindowActive(true)
	// 先等它发出：待发槽只保留最新一条，紧接着推同步点会覆盖它。
	want := []session.PasteboardContent{{Text: "只要文本"}, {Text: "大图文本"}}
	waitContents(t, tt, r, want...)
	syncPointContents(t, tt, r, want...)
}

func TestClipboardPNGLoop(t *testing.T) {
	tt, r := connectClip(t, "")
	defer tt.Close()
	img := testPNG(t, 7)
	sendUpdate(tt, r, session.Update{PasteboardPNG: img})
	reactivate(tt) // Mac 发来的图片写入本地后，激活不回发
	syncPointContents(t, tt, r)
}

// clipMenu 打开“输入 > 剪贴板”子菜单，返回两项的勾选状态，然后收起菜单。
func clipMenu(t *testing.T, tt *appTester) (toMac, fromMac bool) {
	t.Helper()
	if err := tt.Click("输入"); err != nil {
		t.Fatal(err)
	}
	m := tt.SystemMenu()
	if m == nil {
		t.Fatal("菜单未打开")
	}
	for _, it := range m.Items {
		if it.Label != "剪贴板" {
			continue
		}
		for _, sub := range it.Submenu.Items {
			switch sub.Label {
			case "本机 → Mac":
				toMac = sub.Checked
			case "Mac → 本机":
				fromMac = sub.Checked
			}
		}
		tt.Key(0, ui.KeyEscape)
		return
	}
	t.Fatal("找不到“剪贴板”子菜单")
	return
}

// clickClip 点“输入 > 剪贴板”里的一项。
func clickClip(t *testing.T, tt *appTester, item string) {
	t.Helper()
	if err := tt.Click("输入"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("剪贴板", item); err != nil {
		t.Fatal(err)
	}
}

func TestClipboardMenuDefaultsChecked(t *testing.T) {
	tt, _ := connectOK(t)
	defer tt.Close()
	if to, from := clipMenu(t, tt); !to || !from {
		t.Fatalf("默认两项都应勾选，实际 %v %v", to, from)
	}
}

func TestClipboardToMacSwitch(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, dialed, reply := setupWith(t, st)
	defer tt.Close()
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	clickClip(t, tt, "本机 → Mac")
	d := untilSaved(t, tt, st, "保存本机→Mac", func(d profiles.Data) bool { return !d.Settings.ClipboardToMac })
	if !d.Settings.ClipboardFromMac {
		t.Fatalf("另一项不应变：%+v", d.Settings)
	}
	if to, from := clipMenu(t, tt); to || !from {
		t.Fatalf("勾选状态 %v %v", to, from)
	}
	// 关闭后重新激活不发送。
	tt.SetWindowActive(false)
	tt.SetClipboard("关闭期间")
	tt.SetWindowActive(true)
	for i := 0; i < 200; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if got := r.sentClips(t); len(got) != 0 {
		t.Fatalf("关闭后不应发送，实际 %q", got)
	}
	// 重新打开后不立即推送，下一次激活才发送。
	clickClip(t, tt, "本机 → Mac")
	untilSaved(t, tt, st, "保存重新打开", func(d profiles.Data) bool { return d.Settings.ClipboardToMac })
	if got := r.sentClips(t); len(got) != 0 {
		t.Fatalf("重新打开不应立即发送，实际 %q", got)
	}
	reactivate(tt)
	waitClips(t, tt, r, "关闭期间")
}

func TestClipboardFromMacSwitch(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, dialed, reply := setupWith(t, st)
	defer tt.Close()
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	clickClip(t, tt, "Mac → 本机")
	d := untilSaved(t, tt, st, "保存Mac→本机", func(d profiles.Data) bool { return !d.Settings.ClipboardFromMac })
	if !d.Settings.ClipboardToMac {
		t.Fatalf("另一项不应变：%+v", d.Settings)
	}
	sendUpdate(tt, r, session.Update{MiscStatus: []uint16{2}})
	if r.fetchCount() != 0 {
		t.Fatalf("关闭后不应 fetch，次数 %d", r.fetchCount())
	}
	sendUpdate(tt, r, session.Update{Pasteboard: ptr("来自 Mac")})
	if got := tt.Clipboard(); got != "" {
		t.Fatalf("关闭后不应写本地，实际 %q", got)
	}
	clickClip(t, tt, "Mac → 本机")
	untilSaved(t, tt, st, "保存重新打开", func(d profiles.Data) bool { return d.Settings.ClipboardFromMac })
	sendUpdate(tt, r, session.Update{MiscStatus: []uint16{2}})
	if r.fetchCount() != 1 {
		t.Fatalf("重新打开后应 fetch，次数 %d", r.fetchCount())
	}
	sendUpdate(tt, r, session.Update{Pasteboard: ptr("来自 Mac")})
	if got := tt.Clipboard(); got != "来自 Mac" {
		t.Fatalf("重新打开后应写本地，实际 %q", got)
	}
}

func TestClipboardSwitchesRestoredFromSettings(t *testing.T) {
	st := newFakeStore(devProfile())
	st.data.Settings.ClipboardToMac = false
	st.data.Settings.ClipboardFromMac = false
	tt, dialed, reply := setupWith(t, st)
	defer tt.Close()
	tt.SetClipboard("本地")
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	if to, from := clipMenu(t, tt); to || from {
		t.Fatalf("应恢复为都不勾选，实际 %v %v", to, from)
	}
	sendUpdate(tt, r, session.Update{MiscStatus: []uint16{2}})
	sendUpdate(tt, r, session.Update{Pasteboard: ptr("来自 Mac")})
	if r.fetchCount() != 0 || tt.Clipboard() != "本地" {
		t.Fatalf("两个方向都应关闭：fetch %d，剪贴板 %q", r.fetchCount(), tt.Clipboard())
	}
	reactivate(tt)
	for i := 0; i < 200; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if got := r.sentClips(t); len(got) != 0 {
		t.Fatalf("不应发送，实际 %q", got)
	}
}

func TestPresetSavedAndRestored(t *testing.T) {
	var h hookFake
	h.install(t, true)
	tt, st, r := presetKeysSetup(t)
	clickPreset(t, tt, "Mac 键位")
	d := untilSaved(t, tt, st, "保存预设", func(d profiles.Data) bool { return d.Settings.CtrlAsCommand })
	tt.Close()
	_ = r

	// 带保存的预设和系统键开关启动：新会话是 Ctrl→⌘，系统键按保存的值（关），Ctrl+C 按 PresetMac 发送。
	st2 := newFakeStore(devProfile())
	st2.data.Settings = d.Settings
	tt2, dialed2, reply2 := setupWith(t, st2)
	defer tt2.Close()
	r2, _ := connectCard(t, tt2, dialed2, reply2, "mac.local")
	withFrame(t, tt2, r2, 200, 100)
	if !tt2.HasExactText("Ctrl→⌘") {
		t.Fatalf("应显示 Ctrl→⌘：%q", tt2.Texts())
	}
	if keysChecked(t, tt2) {
		t.Fatal("Ctrl→⌘ 下系统键应按保存的开关（关）")
	}
	if err := tt2.Focus("远程画面"); err != nil {
		t.Fatal(err)
	}
	tt2.CodeDown(ui.Ctrl, ui.CodeControlLeft)
	tt2.CodeDown(ui.Ctrl, ui.CodeKeyC)
	tt2.CodeUp(ui.Ctrl, ui.CodeKeyC)
	tt2.CodeUp(0, ui.CodeControlLeft)
	checkKeys(t, waitKeys(t, tt2, r2, 4), []keyCall{{0xffeb, true}, {0x63, true}, {0x63, false}, {0xffeb, false}})
}

func TestPresetCtrlRestoresUserSystemKeysOn(t *testing.T) {
	var h hookFake
	h.install(t, true)
	st := newFakeStore(devProfile())
	st.data.Settings.CtrlAsCommand = true
	st.data.Settings.SystemKeys = true
	tt, dialed, reply := setupWith(t, st)
	defer tt.Close()
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	withFrame(t, tt, r, 200, 100)
	if !tt.HasExactText("Ctrl→⌘") || !keysChecked(t, tt) || h.installs != 1 {
		t.Fatalf("应按保存的开关开启系统键，安装 %d 次，文字 %q", h.installs, tt.Texts())
	}
}

func TestPresetKeptAcrossReconnect(t *testing.T) {
	tt, dialed, reply := setup(t)
	defer tt.Close()
	connect := func() {
		r, _ := connectCard(t, tt, dialed, reply, "mac.local")
		withFrame(t, tt, r, 200, 100)
	}
	connect()
	clickPreset(t, tt, "Mac 键位")
	if err := tt.Click("断开"); err != nil {
		t.Fatal(err)
	}
	connect()
	if !tt.HasExactText("Ctrl→⌘") {
		t.Fatalf("重连后应保持 Ctrl→⌘：%q", tt.Texts())
	}
}

// 先改剪贴板开关和预设，再切统计项，保存的配置里这些字段不能被冲掉。
func TestStatToggleKeepsOtherSettings(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, dialed, reply := setupWith(t, st)
	defer tt.Close()
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	withFrame(t, tt, r, 200, 100)
	clickClip(t, tt, "本机 → Mac")
	clickClip(t, tt, "Mac → 本机")
	clickPreset(t, tt, "Mac 键位")
	untilSaved(t, tt, st, "保存新字段", func(d profiles.Data) bool {
		return !d.Settings.ClipboardToMac && !d.Settings.ClipboardFromMac && d.Settings.CtrlAsCommand
	})
	if err := tt.Click("状态"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("内存"); err != nil {
		t.Fatal(err)
	}
	d := untilSaved(t, tt, st, "保存内存", func(d profiles.Data) bool { return !d.Settings.ShowMemory })
	if d.Settings.ClipboardToMac || d.Settings.ClipboardFromMac || !d.Settings.CtrlAsCommand {
		t.Fatalf("切统计项冲掉了其他设置：%+v", d.Settings)
	}
}
