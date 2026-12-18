package ui

import (
	"encoding/json"
	"errors"
	"image"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rehtt/ard-view/decode"
	"github.com/Rehtt/ard-view/internal/hpmedia"
	"github.com/Rehtt/ard-view/internal/hpstream"
	"github.com/Rehtt/ard-view/internal/profiles"
	"github.com/Rehtt/ard-view/internal/session"
	"github.com/egoist/mygo/ui"
)

// hpRemote 是实现 videoSource 的假 Remote。
type hpRemote struct {
	*fakeRemote
	video    chan hpmedia.AccessUnit
	keyReqs  atomic.Int32
	closeVid sync.Once
	stats    atomic.Pointer[hpstream.Stats] // 非空时覆盖默认的 HPStats
	rmu      sync.Mutex
	resizes  []image.Point // ResizeDisplay 的调用记录
}

func (r *hpRemote) ResizeDisplay(w, h int) error {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	r.resizes = append(r.resizes, image.Pt(w, h))
	return nil
}

func (r *hpRemote) resizeCalls() []image.Point {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	return append([]image.Point(nil), r.resizes...)
}

func newHPRemote() *hpRemote {
	return &hpRemote{fakeRemote: newFakeRemote(), video: make(chan hpmedia.AccessUnit, 64)}
}

func (r *hpRemote) Video() <-chan hpmedia.AccessUnit { return r.video }
func (r *hpRemote) RequestKeyframe()                 { r.keyReqs.Add(1) }

func (r *hpRemote) HPStats() (hpstream.Stats, bool) {
	if st := r.stats.Load(); st != nil {
		return *st, true
	}
	return hpstream.Stats{Stage: "已应答", Datagrams: 7, Foreign: 1, AuthFail: 2, RTP: 4, AudioDatagrams: 9, AudioRTP: 8, AudioAuthFail: 1, Units: 3, Lost: 5, Overflow: 6}, true
}

// Close 与真实 Conn 一致：关闭后 Video channel 也关闭。
func (r *hpRemote) Close() error {
	_ = r.fakeRemote.Close()
	r.closeVid.Do(func() { close(r.video) })
	return nil
}

// fakeDecoder 按 results 依次返回；用完后重复最后一项。
type fakeDecoder struct {
	mu      sync.Mutex
	calls   int
	errAt   map[int]bool // 第 n 次（从 1 起）调用返回错误
	w, h    int
	closed  atomic.Int32
	decoded chan struct{}
}

func (d *fakeDecoder) Decode([]byte) (*image.RGBA, error) {
	d.mu.Lock()
	d.calls++
	n := d.calls
	d.mu.Unlock()
	if d.decoded != nil {
		d.decoded <- struct{}{}
	}
	if d.errAt[n] {
		return nil, errors.New("坏帧")
	}
	return image.NewRGBA(image.Rect(0, 0, d.w, d.h)), nil
}

func (d *fakeDecoder) DecodeYUV(unit []byte, _ *decode.YUVFrame) (decode.VideoFrame, error) {
	img, err := d.Decode(unit)
	return decode.VideoFrame{RGBA: img}, err
}
func (d *fakeDecoder) Close() { d.closed.Add(1) }
func (d *fakeDecoder) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

// hwFakeDecoder 额外实现 Info/HWError，模拟能报告硬解状态的解码器。
type hwFakeDecoder struct {
	fakeDecoder
	info  decode.FrameInfo
	hwErr string
}

func (d *hwFakeDecoder) Info() decode.FrameInfo { return d.info }
func (d *hwFakeDecoder) HWError() string        { return d.hwErr }

func (d *hwFakeDecoder) DecodeYUV(unit []byte, dst *decode.YUVFrame) (decode.VideoFrame, error) {
	if !d.info.HW {
		return d.fakeDecoder.DecodeYUV(unit, dst)
	}
	*dst = decode.YUVFrame{
		Width: d.w, Height: d.h, Format: decode.NV12, Matrix: decode.BT709,
		Strides: [3]int{d.w, d.w}, Planes: [3][]byte{make([]byte, d.w*d.h), make([]byte, d.w*d.h/2)},
	}
	return decode.VideoFrame{YUV: dst}, nil
}

func useDecoder(t *testing.T, d videoDecoder, err error) *atomic.Int32 {
	t.Helper()
	var made atomic.Int32
	old := newVideoDecoder
	newVideoDecoder = func(bool) (videoDecoder, error) {
		made.Add(1)
		if err != nil {
			return nil, err
		}
		return d, nil
	}
	t.Cleanup(func() { newVideoDecoder = old })
	return &made
}

func hpProfile() profiles.Profile {
	p := devProfile()
	p.HighPerformance = true
	return p
}

func connectHP(t *testing.T, dec *fakeDecoder) (*appTester, *hpRemote, dialCall) {
	t.Helper()
	return connectHPStats(t, dec, nil)
}

// connectHPStats 在拨号前为假 remote 设好统计，避免默认统计里的数据报数触发“已收到数据”。
func connectHPStats(t *testing.T, dec *fakeDecoder, st *hpstream.Stats) (*appTester, *hpRemote, dialCall) {
	t.Helper()
	tt, r, got, _ := connectHPWith(t, dec, st, hpProfile())
	return tt, r, got
}

// connectHPWith 用指定设备建立高性能会话，同时返回假 store。
func connectHPWith(t *testing.T, dec videoDecoder, st *hpstream.Stats, p profiles.Profile) (*appTester, *hpRemote, dialCall, *fakeStore) {
	t.Helper()
	useDecoder(t, dec, nil)
	store := newFakeStore(p)
	tt, dialed, reply := setupWith(t, store)
	r := newHPRemote()
	r.stats.Store(st)
	reply <- func() (Remote, error) { return r, nil }
	doubleClick(t, tt, "mac.local")
	got := waitDial(t, tt, dialed)
	until(t, tt, "会话视图", func() bool { return tt.HasExactText("断开") })
	return tt, r, got, store
}

func TestHPFrameUpdatesPicture(t *testing.T) {
	dec := &fakeDecoder{w: 64, h: 48}
	tt, r, got := connectHP(t, dec)
	defer tt.Close()
	if !got.hp || got.adaptive {
		t.Fatalf("应以高性能拨号：%+v", got)
	}
	r.video <- hpmedia.AccessUnit{{0x65, 1}}
	until(t, tt, "画面尺寸更新", func() bool { return tt.HasText("64×48") })
}

// 假 remote 不清理 Rects/Resized/Layout：UI 侧也不能用 Framebuffer 盖住解码画面。
func TestHPIgnoresFramebufferUpdates(t *testing.T) {
	dec := &fakeDecoder{w: 64, h: 48}
	tt, r, _ := connectHP(t, dec)
	defer tt.Close()
	r.video <- hpmedia.AccessUnit{{0x65, 1}}
	until(t, tt, "画面尺寸更新", func() bool { return tt.HasText("64×48") })
	r.updates <- session.Update{
		Rects:   []image.Rectangle{r.fb.Rect},
		Resized: true,
		Layout:  &session.Layout{PixelWidth: 8, PixelHeight: 6},
	}
	// 再送一个更新确保上一个已被读 goroutine 处理完。
	r.updates <- session.Update{}
	for i := 0; i < 50; i++ {
		tt.Frame()
	}
	if tt.HasText("8×6") || !tt.HasText("64×48") {
		t.Fatalf("画面不应被帧缓冲替换：%q", tt.Texts())
	}
}

// toggleDebug 点“状态”菜单里的“调试信息”。
func toggleDebug(t *testing.T, tt *appTester) {
	t.Helper()
	if err := tt.Click("状态"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem("调试信息"); err != nil {
		t.Fatal(err)
	}
}

func TestHPDiagnosticLine(t *testing.T) {
	dec := &fakeDecoder{w: 64, h: 48, errAt: map[int]bool{1: true}}
	tt, r, _ := connectHP(t, dec)
	defer tt.Close()
	toggleDebug(t, tt)
	r.video <- hpmedia.AccessUnit{{0x41, 0}}
	r.video <- hpmedia.AccessUnit{{0x65, 1}}
	until(t, tt, "诊断行", func() bool {
		return tt.HasText("HP：已应答 · 布局 0×0 · offer 0/应答 0 · 视频包 7（他处 1，认证失败 2，RTP 4）· 音频包 9（RTP 8，认证失败 1）· 声音 0/0/0 缓冲 0ms · 帧 3 · 丢包 5 · 溢出 6 · 解码 2/1/1 · 错误：坏帧")
	})
}

func TestHPDiagnosticDecodeMethod(t *testing.T) {
	cases := []struct {
		name string
		dec  *hwFakeDecoder
		want string
	}{
		{"硬解", &hwFakeDecoder{info: decode.FrameInfo{HW: true, PixFmt: "nv12"}}, "解码 d3d11va/nv12"},
		{"软解", &hwFakeDecoder{info: decode.FrameInfo{PixFmt: "yuv420p"}}, "解码 软件/yuv420p"},
		{"设备失败", &hwFakeDecoder{info: decode.FrameInfo{PixFmt: "yuv420p"}, hwErr: "无设备"}, "解码 软件（硬解不可用：无设备）"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.dec.w, c.dec.h = 64, 48
			tt, r, _, _ := connectHPWith(t, c.dec, nil, hpProfile())
			defer tt.Close()
			toggleDebug(t, tt)
			r.video <- hpmedia.AccessUnit{{0x65, 1}}
			until(t, tt, "解码方式", func() bool { return tt.HasText(c.want) })
		})
	}
}

func TestHPDiagnosticNoMethodWithoutInfo(t *testing.T) {
	dec := &fakeDecoder{w: 64, h: 48}
	tt, r, _ := connectHP(t, dec)
	defer tt.Close()
	toggleDebug(t, tt)
	r.video <- hpmedia.AccessUnit{{0x65, 1}}
	until(t, tt, "解码 1/1/0", func() bool { return tt.HasText("解码 1/1/0") })
	if tt.HasText("解码 软件") || tt.HasText("d3d11va") {
		t.Fatal("假解码器不应显示解码方式")
	}
}

func TestHPDecodeErrorRequestsKeyframe(t *testing.T) {
	dec := &fakeDecoder{w: 64, h: 48, errAt: map[int]bool{1: true, 2: true, 3: true}}
	tt, r, _ := connectHP(t, dec)
	defer tt.Close()
	for i := 0; i < 3; i++ {
		r.video <- hpmedia.AccessUnit{{0x41, byte(i)}}
	}
	until(t, tt, "请求了关键帧", func() bool { return r.keyReqs.Load() == 3 })
	if !tt.HasExactText("断开") {
		t.Fatal("解码出错不应断开会话")
	}
	r.video <- hpmedia.AccessUnit{{0x65, 9}}
	until(t, tt, "恢复出画面", func() bool { return tt.HasText("64×48") })
}

// 主线程不 pump 时，Post 最多挂一个。
func TestHPSlotCoalesces(t *testing.T) {
	l := &latestFrame{}
	a, b := image.NewRGBA(image.Rect(0, 0, 1, 1)), image.NewRGBA(image.Rect(0, 0, 2, 2))
	bitmap := ui.NewBitmap(a)
	if !l.put(decode.VideoFrame{RGBA: a}) {
		t.Fatal("空槽第一次 put 应返回 true")
	}
	if l.put(decode.VideoFrame{RGBA: b}) {
		t.Fatal("槽非空时不应再 Post")
	}
	if got := l.show(bitmap); got != b.Rect.Size() {
		t.Fatal("应取到最新一帧")
	}
	if l.show(bitmap) != (image.Point{}) || !l.put(decode.VideoFrame{RGBA: a}) {
		t.Fatal("取走后槽应为空")
	}
}

func TestHPSlotKeepsDisplayedYUV(t *testing.T) {
	var slot latestFrame
	rgba := image.NewRGBA(image.Rect(0, 0, 1, 1))
	bitmap := ui.NewBitmap(rgba)
	publish := func(value byte) *decode.YUVFrame {
		buf := slot.writable()
		buf.Width, buf.Height = 2, 2
		buf.Format, buf.Matrix = decode.NV12, decode.BT709
		buf.Strides = [3]int{2, 2}
		if buf.Planes[0] == nil {
			buf.Planes = [3][]byte{make([]byte, 4), make([]byte, 2)}
		}
		buf.Planes[0][0] = value
		slot.put(decode.VideoFrame{YUV: buf})
		return buf
	}
	first := publish(0)
	if got := slot.show(bitmap); got != image.Pt(2, 2) {
		t.Fatalf("显示尺寸 %v", got)
	}
	previous := first
	for i := 1; i <= 50; i++ {
		buf := publish(byte(i))
		if buf == previous || first.Planes[0][0] != 0 {
			t.Fatal("覆盖了待显示或正在显示的缓冲")
		}
		previous = buf
	}
	slot.show(bitmap)
	if slot.displayed != previous || previous.Planes[0][0] != 50 || slot.writable() != first {
		t.Fatal("没有显示最新帧并释放原缓冲")
	}
	slot.put(decode.VideoFrame{RGBA: rgba})
	if slot.show(bitmap) != rgba.Rect.Size() || slot.displayed != nil {
		t.Fatal("RGBA 回落未释放 YUV 显示缓冲")
	}
}

// 连续送很多帧而不运行主线程帧循环，之后一次 pump 只显示最新一帧。
func TestHPManyFramesNoBacklog(t *testing.T) {
	dec := &fakeDecoder{w: 64, h: 48, decoded: make(chan struct{}, 200)}
	tt, r, _ := connectHP(t, dec)
	defer tt.Close()
	const n = 50
	for i := 0; i < n; i++ {
		r.video <- hpmedia.AccessUnit{{0x41, byte(i)}}
	}
	for dec.count() < n {
		runtimeYield()
	}
	until(t, tt, "最新一帧显示", func() bool { return tt.HasText("64×48") })
}

func TestHPDecoderFailureNoDial(t *testing.T) {
	made := useDecoder(t, nil, errors.New("缺少 avcodec-62.dll"))
	tt, dialed, _ := setupWith(t, newFakeStore(hpProfile()))
	defer tt.Close()
	doubleClick(t, tt, "mac.local")
	until(t, tt, "连接失败", func() bool { return tt.HasText("连接失败：mac.local · 缺少 avcodec-62.dll") })
	select {
	case <-dialed:
		t.Fatal("解码器失败时不应拨号")
	default:
	}
	if made.Load() != 1 {
		t.Fatalf("解码器工厂调用次数 %d", made.Load())
	}
}

func TestHPDialFailureClosesDecoder(t *testing.T) {
	dec := &fakeDecoder{w: 64, h: 48}
	useDecoder(t, dec, nil)
	tt, dialed, reply := setupWith(t, newFakeStore(hpProfile()))
	defer tt.Close()
	reply <- func() (Remote, error) { return nil, errors.New("拒绝") }
	doubleClick(t, tt, "mac.local")
	waitDial(t, tt, dialed)
	until(t, tt, "连接失败", func() bool { return tt.HasText("连接失败：mac.local · 拒绝") })
	if dec.closed.Load() != 1 {
		t.Fatalf("拨号失败应关闭解码器，实际 %d", dec.closed.Load())
	}
}

func TestHPDisconnectClosesDecoder(t *testing.T) {
	dec := &fakeDecoder{w: 64, h: 48}
	tt, r, _ := connectHP(t, dec)
	defer tt.Close()
	r.video <- hpmedia.AccessUnit{{0x65, 1}}
	until(t, tt, "画面", func() bool { return tt.HasText("64×48") })
	if err := tt.Click("断开"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "解码器已关闭", func() bool { return dec.closed.Load() == 1 })
	until(t, tt, "设备页", func() bool { return tt.HasExactText("保存的设备") })
	if r.closes.Load() == 0 {
		t.Fatal("应关闭 Remote")
	}
}

func TestHPNoScaleButton(t *testing.T) {
	dec := &fakeDecoder{w: 64, h: 48}
	tt, _, _ := connectHP(t, dec)
	defer tt.Close()
	if _, ok := tt.Find("缩放"); ok {
		t.Fatal("高性能会话不应有缩放按钮")
	}
	if _, ok := tt.Find("显示器"); ok {
		t.Fatal("高性能会话不应有显示器按钮")
	}
	// 标准会话仍有缩放按钮。
	tt2, _ := connectOK(t)
	defer tt2.Close()
	if _, ok := tt2.Find("缩放"); !ok {
		t.Fatal("标准会话应有缩放按钮")
	}
}

func TestEditQualityThreeWay(t *testing.T) {
	for _, c := range []struct {
		click   string
		adp, hp bool
	}{{"Adaptive", true, false}, {"高性能", false, true}, {"无损", false, false}} {
		st := newFakeStore(devProfile())
		tt, _, _ := setupWith(t, st)
		menuPick(t, tt, "mac.local", "配置…")
		if err := tt.Click(c.click); err != nil {
			t.Fatal(err)
		}
		if err := tt.Click("保存"); err != nil {
			t.Fatal(err)
		}
		d := untilSaved(t, tt, st, "保存画质", func(d profiles.Data) bool { return len(d.Profiles) == 1 })
		if p := d.Profiles[0]; p.Adaptive != c.adp || p.HighPerformance != c.hp {
			t.Fatalf("点 %s：%+v", c.click, p)
		}
		tt.Close()
	}
	// 表单层校验：互斥，且两个都为真的旧数据按高性能显示。
	for _, c := range []struct {
		q       int
		adp, hp bool
	}{{0, false, false}, {1, true, false}, {2, false, true}} {
		f := newEditForm(devProfile(), false)
		f.quality.Set(c.q)
		p, msg := f.validate()
		if msg != "" || p.Adaptive != c.adp || p.HighPerformance != c.hp {
			t.Fatalf("quality=%d：%+v %q", c.q, p, msg)
		}
	}
	both := devProfile()
	both.Adaptive, both.HighPerformance = true, true
	if q := newEditForm(both, false).quality.Peek(); q != 2 {
		t.Fatalf("两个都为真应按高性能处理，实际 %d", q)
	}
}

func TestHighPerformanceJSONRoundTrip(t *testing.T) {
	b, err := json.Marshal(profiles.Profile{ID: "x", HighPerformance: true})
	if err != nil {
		t.Fatal(err)
	}
	var p profiles.Profile
	if err := json.Unmarshal(b, &p); err != nil || !p.HighPerformance {
		t.Fatalf("%s %v", b, err)
	}
}

func runtimeYield() { runtime.Gosched() }

const noUDPHintText = "没有收到 Mac 的媒体数据"

func advanceSeconds(tt *appTester, n int) {
	for i := 0; i < n; i++ {
		tt.Advance(time.Second)
	}
}

func TestHPNoUDPHint(t *testing.T) {
	tt, r, _ := connectHPStats(t, &fakeDecoder{w: 64, h: 48}, &hpstream.Stats{Stage: "已发出", Offered: true})
	defer tt.Close()
	advanceSeconds(tt, 1) // 第一次看到 Offered
	advanceSeconds(tt, 4)
	if tt.HasText(noUDPHintText) {
		t.Fatalf("不满 5 秒不应提示：%q", tt.Texts())
	}
	advanceSeconds(tt, 2)
	until(t, tt, "无 UDP 提示", func() bool { return tt.HasText(noUDPHintText) })
	r.stats.Store(&hpstream.Stats{Stage: "已发出", Offered: true, Datagrams: 1})
	advanceSeconds(tt, 1)
	until(t, tt, "提示消失", func() bool { return !tt.HasText(noUDPHintText) })
}

func TestHPNoHintWithoutOffer(t *testing.T) {
	tt, _, _ := connectHPStats(t, &fakeDecoder{w: 64, h: 48}, &hpstream.Stats{Stage: "未开始"})
	defer tt.Close()
	advanceSeconds(tt, 30)
	if tt.HasText(noUDPHintText) {
		t.Fatalf("未发 offer 不应提示：%q", tt.Texts())
	}
}

func TestStdSessionNoHint(t *testing.T) {
	tt, _ := connectOK(t)
	defer tt.Close()
	advanceSeconds(tt, 30)
	if tt.HasText(noUDPHintText) {
		t.Fatalf("标准会话不应提示：%q", tt.Texts())
	}
}

func TestHPHintClearsOnAudioOnly(t *testing.T) {
	tt, r, _ := connectHPStats(t, &fakeDecoder{w: 64, h: 48}, &hpstream.Stats{Stage: "已发出", Offered: true})
	defer tt.Close()
	advanceSeconds(tt, 7)
	until(t, tt, "无 UDP 提示", func() bool { return tt.HasText(noUDPHintText) })
	r.stats.Store(&hpstream.Stats{Stage: "已发出", Offered: true, AudioDatagrams: 1})
	advanceSeconds(tt, 1)
	until(t, tt, "提示消失", func() bool { return !tt.HasText(noUDPHintText) })
	// 之后即使计数回到 0 也不再出现。
	r.stats.Store(&hpstream.Stats{Stage: "已发出", Offered: true})
	advanceSeconds(tt, 10)
	if tt.HasText(noUDPHintText) {
		t.Fatalf("收到过数据后不应再提示：%q", tt.Texts())
	}
}

// 高性能会话的鼠标坐标以 Mac 确认的布局为准：解码帧仍是旧尺寸时，中心点也映射到布局的中心。
func TestHPMouseUsesLayoutSize(t *testing.T) {
	dec := &fakeDecoder{w: 384, h: 216} // 与布局同为 16:9，模拟尚未换尺寸的旧帧
	tt, r, _ := connectHP(t, dec)
	defer tt.Close()
	r.video <- hpmedia.AccessUnit{{0x65, 1}}
	until(t, tt, "画面尺寸更新", func() bool { return tt.HasText("384×216") })
	sendUpdate(tt, r.fakeRemote, session.Update{Layout: &session.Layout{PixelWidth: 1920, PixelHeight: 1080}})
	box, ok := tt.Find("远程画面")
	if !ok {
		t.Fatal("找不到画面元素")
	}
	p := box.Center()
	tt.PressButton(p, 0, 1)
	tt.ReleaseButton(p, 0)
	until(t, tt, "发送事件", func() bool { return len(r.events()) >= 3 })
	ev := r.events()
	for _, e := range ev[len(ev)-3:] {
		if e.x < 958 || e.x > 962 || e.y < 538 || e.y > 542 {
			t.Fatalf("坐标应约为 (960,540)：%+v", ev)
		}
	}
}

func TestHPDiagnosticLineResize(t *testing.T) {
	st := &hpstream.Stats{Stage: "已应答", LayoutW: 1920, LayoutH: 1080, Resizes: 2, Offers: 2, Answers: 3}
	tt, _, _ := connectHPStats(t, &fakeDecoder{w: 64, h: 48}, st)
	defer tt.Close()
	toggleDebug(t, tt)
	until(t, tt, "诊断行", func() bool {
		return tt.HasText("HP：已应答 · 布局 1920×1080 · 调整 2 次 · offer 2/应答 3 · 视频包")
	})
}

func TestHPTarget(t *testing.T) {
	for _, c := range []struct {
		w, h, dpi float64
		want      image.Point
	}{
		{1001, 701, 1, image.Pt(1000, 696)},
		{300, 200, 1, image.Pt(640, 480)},
		{5000, 3000, 1, image.Pt(3840, 2160)},
		{1000, 700, 1.25, image.Pt(1248, 872)},
	} {
		if got := hpTarget(c.w, c.h, c.dpi); got != c.want {
			t.Errorf("hpTarget(%v,%v,%v) = %v，期望 %v", c.w, c.h, c.dpi, got, c.want)
		}
	}
}

// 高性能会话：窗口尺寸变化防抖 800 ms 后恰好请求一次，尺寸不变不再请求。
func TestHPResizeDebounce(t *testing.T) {
	old := windowDPIScale
	windowDPIScale = func(uintptr) float64 { return 1 }
	defer func() { windowDPIScale = old }()
	tt, r, _ := connectHP(t, &fakeDecoder{w: 64, h: 48})
	defer tt.Close()
	want := func() image.Point {
		box, ok := tt.Find("远程画面")
		if !ok {
			t.Fatal("找不到画面元素")
		}
		return hpTarget(float64(box.W), float64(box.H), 1)
	}
	tt.Resize(900, 600)
	tt.Advance(time.Second) // 让会话建立和首次布局触发的防抖先走完
	until(t, tt, "首次请求", func() bool { return len(r.resizeCalls()) >= 1 })
	base := len(r.resizeCalls())
	tt.Resize(1100, 800)
	tt.Advance(300 * time.Millisecond)
	tt.Resize(1200, 760)
	tt.Advance(499 * time.Millisecond)
	if n := len(r.resizeCalls()); n != base {
		t.Fatalf("防抖期内不应请求：%d %v", n-base, r.resizeCalls())
	}
	tt.Advance(301 * time.Millisecond)
	until(t, tt, "请求一次", func() bool { return len(r.resizeCalls()) == base+1 })
	if got := r.resizeCalls()[base]; got != want() {
		t.Fatalf("请求 %v，期望 %v", got, want())
	}
	// 同尺寸再触发：不再请求。
	tt.Resize(1200, 760)
	tt.Advance(2 * time.Second)
	time.Sleep(50 * time.Millisecond)
	if n := len(r.resizeCalls()); n != base+1 {
		t.Fatalf("尺寸不变不应再请求：%d", n-base)
	}
}

// stdResizeRemote 是会记录 ResizeDisplay 的标准会话 remote。
type stdResizeRemote struct {
	*fakeRemote
	calls atomic.Int32
}

func (r *stdResizeRemote) ResizeDisplay(int, int) error { r.calls.Add(1); return nil }

func TestStdSessionNoResizeDisplay(t *testing.T) {
	tt, dialed, reply := setupWith(t, newFakeStore(devProfile()))
	r := &stdResizeRemote{fakeRemote: newFakeRemote()}
	reply <- func() (Remote, error) { return r, nil }
	doubleClick(t, tt, "mac.local")
	waitDial(t, tt, dialed)
	until(t, tt, "会话视图", func() bool { return tt.HasExactText("断开") })
	defer tt.Close()
	tt.Resize(1100, 800)
	tt.Advance(3 * time.Second)
	time.Sleep(50 * time.Millisecond)
	if n := r.calls.Load(); n != 0 {
		t.Fatalf("标准会话不应调用 ResizeDisplay：%d", n)
	}
}

// 布局 1600×900，元素接近方形：中心点映射到 (800,450)，letterbox 区域不发按下。
func TestHPMouseLetterbox(t *testing.T) {
	tt, r, _ := connectHP(t, &fakeDecoder{w: 64, h: 48})
	defer tt.Close()
	r.video <- hpmedia.AccessUnit{{0x65, 1}}
	until(t, tt, "画面尺寸更新", func() bool { return tt.HasText("64×48") })
	sendUpdate(tt, r.fakeRemote, session.Update{Layout: &session.Layout{PixelWidth: 1600, PixelHeight: 900}})
	tt.Resize(1000, 1000)
	tt.Advance(time.Second)
	box, ok := tt.Find("远程画面")
	if !ok {
		t.Fatal("找不到画面元素")
	}
	if box.W/box.H > 1.5 {
		t.Skipf("元素不够方：%v×%v", box.W, box.H)
	}
	p := box.Center()
	tt.PressButton(p, 0, 1)
	tt.ReleaseButton(p, 0)
	until(t, tt, "发送事件", func() bool { return len(r.events()) >= 3 })
	for _, e := range r.events() {
		if e.x < 798 || e.x > 802 || e.y < 448 || e.y > 452 {
			t.Fatalf("坐标应约为 (800,450)：%+v", r.events())
		}
	}
	n := len(r.events())
	top := p
	top.Y = box.Y + 2 // 方形元素里 16:9 画面的上边之外
	tt.PressButton(top, 0, 1)
	tt.ReleaseButton(top, 0)
	tt.Advance(100 * time.Millisecond)
	time.Sleep(50 * time.Millisecond)
	for _, e := range r.events()[n:] {
		if e.mask != 0 {
			t.Fatalf("letterbox 不应发按下：%+v", e)
		}
	}
}

// 选项下标：固定分辨率在 hpResChoices 里的位置。
func hpResIdx(t *testing.T, label string) int {
	t.Helper()
	for i, ch := range hpResChoices {
		if ch.label() == label {
			return i
		}
	}
	t.Fatalf("没有分辨率选项 %q", label)
	return 0
}

func chooseHPRes(t *testing.T, tt *appTester, label string) {
	t.Helper()
	if err := tt.Click("分辨率"); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem(label); err != nil {
		t.Fatal(err)
	}
}

// 设备保存了固定分辨率：连接后首个请求就是它，窗口尺寸变化不再请求。
func TestHPFixedResolutionFromProfile(t *testing.T) {
	old := windowDPIScale
	windowDPIScale = func(uintptr) float64 { return 1 }
	defer func() { windowDPIScale = old }()
	p := hpProfile()
	p.HPResolution = hpResIdx(t, "1920×1080")
	tt, r, _, _ := connectHPWith(t, &fakeDecoder{w: 64, h: 48}, nil, p)
	defer tt.Close()
	until(t, tt, "首次请求", func() bool { return len(r.resizeCalls()) >= 1 })
	if got := r.resizeCalls()[0]; got != image.Pt(1920, 1080) {
		t.Fatalf("首次请求 %v", got)
	}
	tt.Resize(900, 600)
	tt.Advance(2 * time.Second)
	tt.Resize(1200, 760)
	tt.Advance(2 * time.Second)
	time.Sleep(50 * time.Millisecond)
	if calls := r.resizeCalls(); len(calls) != 1 {
		t.Fatalf("固定分辨率不应随窗口请求：%v", calls)
	}
}

// 会话中改选分辨率：立即请求并保存；回到跟随窗口立即按元素尺寸请求；重复选择不重复请求。
func TestHPResolutionMenu(t *testing.T) {
	old := windowDPIScale
	windowDPIScale = func(uintptr) float64 { return 1 }
	defer func() { windowDPIScale = old }()
	tt, r, _, store := connectHPWith(t, &fakeDecoder{w: 64, h: 48}, nil, hpProfile())
	defer tt.Close()
	tt.Resize(900, 600)
	tt.Advance(time.Second)
	until(t, tt, "首次请求", func() bool { return len(r.resizeCalls()) >= 1 })
	base := len(r.resizeCalls())

	chooseHPRes(t, tt, "1280×720")
	until(t, tt, "固定分辨率请求", func() bool { return len(r.resizeCalls()) == base+1 })
	if got := r.resizeCalls()[base]; got != image.Pt(1280, 720) {
		t.Fatalf("请求 %v", got)
	}
	until(t, tt, "已保存", func() bool {
		d, ok := store.last()
		return ok && len(d.Profiles) == 1 && d.Profiles[0].HPResolution == hpResIdx(t, "1280×720")
	})
	// 重复选择同一项：不再请求。
	chooseHPRes(t, tt, "1280×720")
	time.Sleep(50 * time.Millisecond)
	if n := len(r.resizeCalls()); n != base+1 {
		t.Fatalf("重复选择不应再请求：%v", r.resizeCalls())
	}
	// 固定分辨率下窗口尺寸变化不请求。
	tt.Resize(1100, 800)
	tt.Advance(2 * time.Second)
	time.Sleep(50 * time.Millisecond)
	if n := len(r.resizeCalls()); n != base+1 {
		t.Fatalf("固定分辨率不应随窗口请求：%v", r.resizeCalls())
	}
	// 回到跟随窗口：立即按元素尺寸请求。
	box, ok := tt.Find("远程画面")
	if !ok {
		t.Fatal("找不到画面元素")
	}
	chooseHPRes(t, tt, "跟随窗口")
	until(t, tt, "跟随窗口请求", func() bool { return len(r.resizeCalls()) == base+2 })
	if got, want := r.resizeCalls()[base+1], hpTarget(float64(box.W), float64(box.H), 1); got != want {
		t.Fatalf("请求 %v，期望 %v", got, want)
	}
}

// 分辨率菜单只在高性能会话出现，缩放菜单只在标准会话出现。
func TestHPResolutionMenuVisibility(t *testing.T) {
	tt, _, _ := connectHP(t, &fakeDecoder{w: 64, h: 48})
	defer tt.Close()
	if _, ok := tt.Find("分辨率"); !ok {
		t.Fatal("高性能会话应有分辨率菜单")
	}
	if _, ok := tt.Find("缩放"); ok {
		t.Fatal("高性能会话不应有缩放菜单")
	}
	tt2, _ := connectOK(t)
	defer tt2.Close()
	if _, ok := tt2.Find("分辨率"); ok {
		t.Fatal("标准会话不应有分辨率菜单")
	}
}

// 调试信息默认隐藏；打开后显示并保存；无 UDP 提示不受开关影响。
func TestHPDebugToggle(t *testing.T) {
	st := &hpstream.Stats{Stage: "已发出", Offered: true}
	tt, r, _ := connectHPStats(t, &fakeDecoder{w: 64, h: 48}, st)
	defer tt.Close()
	_ = r
	advanceSeconds(tt, 12)
	if tt.HasText("HP：") {
		t.Fatalf("默认不应显示诊断行：%q", tt.Texts())
	}
	if !tt.HasText(noUDPHintText) {
		t.Fatalf("关闭调试信息时仍应显示无 UDP 提示：%q", tt.Texts())
	}
	toggleDebug(t, tt)
	until(t, tt, "诊断行", func() bool { return tt.HasText("HP：") })
	if !tt.HasText(noUDPHintText) {
		t.Fatal("无 UDP 提示应保留")
	}
	toggleDebug(t, tt)
	until(t, tt, "诊断行隐藏", func() bool { return !tt.HasText("HP：") })
}

// 调试信息开关保存到设置。
func TestHPDebugSaved(t *testing.T) {
	tt, _, _, store := connectHPWith(t, &fakeDecoder{w: 64, h: 48}, nil, hpProfile())
	defer tt.Close()
	toggleDebug(t, tt)
	until(t, tt, "已保存", func() bool {
		d, ok := store.last()
		return ok && d.Settings.ShowDebug
	})
}
