package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"math"
	"runtime/metrics"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rehtt/ard-view/decode"
	"github.com/Rehtt/ard-view/internal/audioout"
	"github.com/Rehtt/ard-view/internal/frames"
	"github.com/Rehtt/ard-view/internal/hpmedia"
	"github.com/Rehtt/ard-view/internal/hpstream"
	"github.com/Rehtt/ard-view/internal/input"
	"github.com/Rehtt/ard-view/internal/profiles"
	"github.com/Rehtt/ard-view/internal/remote"
	"github.com/Rehtt/ard-view/internal/session"
	"github.com/Rehtt/ard-view/internal/winhook"
	"github.com/Rehtt/ard-view/ui/locales"
	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

// Remote 是会话视图读取更新、发送输入和查询 RTT 的接口。
type Remote interface {
	ReadUpdate() (session.Update, error)
	Framebuffer() *image.RGBA
	ServerInit() session.ServerInit
	RTT() (time.Duration, bool)
	// BytesRead 返回累计收到的字节数；不提供统计时 ok 为 false。
	BytesRead() (uint64, bool)
	SendPointer(mask uint8, x, y int) error
	SendScroll(dx, dy, x, y int) error
	SendKey(keysym uint32, down bool) error
	// SetServerScaling 请求 Mac 按系数（0 到 1）缩小画面。
	SetServerScaling(factor float64) error
	// SetDisplay 选择一块物理显示器；all 为真时选全部显示器组合。
	SetDisplay(all bool, id uint32) error
	FetchPasteboard() error
	SendPasteboard(content session.PasteboardContent) error
	Close() error
}

// videoDecoder 是高性能会话用的 H.264/HEVC 解码器；测试中替换工厂。
type videoDecoder interface {
	Decode(annexB []byte) (*image.RGBA, error)
	DecodeYUV(annexB []byte, dst *decode.YUVFrame) (decode.VideoFrame, error)
	Close()
}

// newVideoDecoder 创建解码器，hevc 为真时解 HEVC，否则解 H.264。失败时错误已说明需要哪些 DLL。
var newVideoDecoder = func(hevc bool) (videoDecoder, error) {
	newHW := decode.NewH264HW
	if hevc {
		newHW = decode.NewHEVCHW
	}
	d, err := newHW()
	if err != nil {
		return nil, err
	}
	return d, nil
}

// videoSource 是高性能会话的 Remote 额外提供的接口：完整访问单元和关键帧请求。
type videoSource interface {
	Video() <-chan hpmedia.AccessUnit
	RequestKeyframe()
}

// audioDecoder 是高性能会话用的音频解码器；测试中替换工厂。
type audioDecoder interface {
	Decode(unit []byte, dst []int16) ([]int16, error)
	Close()
}

// newAudioDecoder 创建 AAC-ELD 解码器。
var newAudioDecoder = func() (audioDecoder, error) {
	d, err := decode.NewAACELD()
	if err != nil {
		return nil, err
	}
	return d, nil
}

// openAudio 打开音频输出；测试中替换。
var openAudio = func() (audioout.Player, error) { return audioout.Open() }

// audioSource 是高性能会话的 Remote 额外提供的接口：音频单元。
type audioSource interface {
	Audio() <-chan hpstream.AudioUnit
}

// hpStatser 是高性能会话的 Remote 额外提供的接口：媒体流诊断计数。
type hpStatser interface {
	HPStats() (hpstream.Stats, bool)
}

// canResize 表示会话可以请求改远端分辨率：高性能会话和虚拟显示器会话。
func (a *activeSession) canResize() bool { return a.hp || a.virtual }

// hpResizer 是高性能会话和虚拟显示器会话的 Remote 额外提供的接口：请求 Mac 把输出改成指定像素尺寸。
type hpResizer interface {
	ResizeDisplay(w, h int) error
}

// hpDiag 是解码 goroutine 的计数，解码 goroutine 写、主线程读。
type hpDiag struct {
	calls, errs, images atomic.Uint64
	// 音频：解出的帧数、解码错误数、丢包数、播放缓冲（毫秒，每次写入后更新）。
	audioFrames, audioErrs, audioLost, audioBufMs atomic.Uint64
	mu                                            sync.Mutex
	lastErr                                       string
	method                                        string // 解码方式文字，空表示不显示
	audioErr                                      string
}

func shortErr(err error) string { return shortText(err.Error()) }

func shortText(s string) string {
	text := []rune(s)
	if len(text) > 80 {
		text = text[:80]
	}
	return string(text)
}

func (d *hpDiag) setErr(err error) {
	d.mu.Lock()
	d.lastErr = shortErr(err)
	d.mu.Unlock()
}

func (d *hpDiag) setAudioErr(err error) {
	d.mu.Lock()
	d.audioErr = shortErr(err)
	d.mu.Unlock()
}

func (d *hpDiag) lastAudioError() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.audioErr
}

func (d *hpDiag) setMethod(m string) {
	d.mu.Lock()
	d.method = m
	d.mu.Unlock()
}

func (d *hpDiag) decodeMethod() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.method
}

// hwInfoer 是可选接口：解码器能报告硬解状态时，诊断里显示解码方式。
type hwInfoer interface {
	Info() decode.FrameInfo
	HWError() string
}

// methodText 在解码 goroutine 里调用（Info 由它更新）。
func methodText(h hwInfoer) string {
	info := h.Info()
	switch {
	case info.HW:
		return locales.MethodHW(info.PixFmt)
	case h.HWError() != "":
		return locales.MethodSoftNoHW(shortText(h.HWError()))
	case info.PixFmt != "":
		return locales.MethodSoft(info.PixFmt)
	}
	return ""
}

func (d *hpDiag) lastError() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lastErr
}

// diagText 拼出高性能会话的诊断行；不含密钥、码流内容和地址。
func diagText(st hpstream.Stats, d *hpDiag) string {
	resize := ""
	if st.Resizes > 0 {
		resize = locales.DiagResizes(int(st.Resizes))
	}
	codec := ""
	if st.Codec != "" {
		codec = st.Codec + " · "
	}
	s := locales.DiagMain(codec, st.Stage, st.LayoutW, st.LayoutH, resize, int(st.Offers), int(st.Answers), int(st.Datagrams), int(st.Foreign), int(st.AuthFail), int(st.RTP),
		int(st.AudioDatagrams), int(st.AudioRTP), int(st.AudioAuthFail),
		int(d.audioFrames.Load()), int(d.audioErrs.Load()), int(d.audioLost.Load()), int(d.audioBufMs.Load()), int(st.Units), int(st.Lost), int(st.Overflow),
		int(d.calls.Load()), int(d.images.Load()), int(d.errs.Load()))
	if m := d.decodeMethod(); m != "" {
		s += " · " + m
	}
	if e := d.lastError(); e != "" {
		s += " · " + locales.DiagError(e)
	}
	if e := d.lastAudioError(); e != "" {
		s += " · " + locales.DiagAudioError(e)
	}
	return s
}

// refreshDiag 刷新高性能会话的诊断行；标准会话什么也不做。
func (a *activeSession) refreshDiag(now time.Time) {
	if !a.hp {
		return
	}
	if hs, ok := a.remote.(hpStatser); ok {
		if st, ok := hs.HPStats(); ok {
			a.diag.Set(diagText(st, a.hpDiag))
			a.updateHint(st, now)
		}
	}
}

// hpNoUDPTimeout 是 offer 发出后等待第一个 UDP 数据报的时限。
const hpNoUDPTimeout = 5 * time.Second

// updateHint 在 offer 发出超过时限仍没有收到任何数据报时给出提示；收到数据报后清除并不再显示。
func (a *activeSession) updateHint(st hpstream.Stats, now time.Time) {
	if st.Datagrams > 0 || st.AudioDatagrams > 0 {
		a.hintDone = true
		a.hpHint.Set("")
		return
	}
	if a.hintDone || !st.Offered {
		return
	}
	if a.offeredAt.IsZero() {
		a.offeredAt = now
	}
	if now.Sub(a.offeredAt) > hpNoUDPTimeout {
		a.hpHint.Set(locales.HpNoUDPHint())
	}
}

// latestFrame 是解码 goroutine 到主线程的“最新一帧”槽：后来的覆盖先前的。
type latestFrame struct {
	mu        sync.Mutex
	buffers   [3]decode.YUVFrame
	displayed *decode.YUVFrame
	shownRGBA *image.RGBA // 回落软解时正在显示的图，供截图用
	pending   decode.VideoFrame
}

// writable 只由解码 goroutine 调用；取出的缓冲在 put 前不会交给位图。
func (l *latestFrame) writable() *decode.YUVFrame {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.buffers {
		buf := &l.buffers[i]
		if buf != l.displayed && buf != l.pending.YUV {
			return buf
		}
	}
	panic("没有可写的视频缓冲")
}

// put 放入新图，返回槽原来是否为空（为空时调用方需要 Post 一次取帧）。
func (l *latestFrame) put(frame decode.VideoFrame) (wasEmpty bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	wasEmpty = l.pending == (decode.VideoFrame{})
	l.pending = frame
	return wasEmpty
}

// show 由主线程调用，直到位图更新返回，旧的显示缓冲才可复用。
func (l *latestFrame) show(bitmap *ui.Bitmap) image.Point {
	l.mu.Lock()
	defer l.mu.Unlock()
	frame := l.pending
	var size image.Point
	if yuv := frame.YUV; yuv != nil {
		bitmap.UpdateYUV(&ui.YUVImage{
			Width: yuv.Width, Height: yuv.Height, Format: ui.YUVFormat(yuv.Format),
			Planes: yuv.Planes, Strides: yuv.Strides, Matrix: ui.YUVMatrix(yuv.Matrix), FullRange: yuv.FullRange,
		})
		size = image.Pt(yuv.Width, yuv.Height)
	} else if frame.RGBA != nil {
		bitmap.Update(frame.RGBA)
		size = frame.RGBA.Rect.Size()
	} else {
		return size
	}
	l.displayed, l.shownRGBA = frame.YUV, frame.RGBA
	l.pending = decode.VideoFrame{}
	return size
}

// Dialer 建立连接并完成认证。ctx 取消时应尽快返回。
type Dialer func(ctx context.Context, host string, port int, user, password string, opts session.Options) (Remote, error)

func dialReal(ctx context.Context, host string, port int, user, password string, opts session.Options) (Remote, error) {
	c, err := remote.DialWith(ctx, host, port, user, password, opts)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Home 是应用的根视图，使用真实的网络连接。
func Home(w *mygo.Window) { app(dialReal, newFileStore(), w, openNativeSession, newNativeTray)() }

// activeSession 是一次已建立的会话，只在主线程上访问。
type activeSession struct {
	window          sessionWindow
	active          ui.Reader[bool]
	clipboardActive atomic.Bool
	view            *sessionView
	remote          Remote
	bitmap          *ui.Bitmap
	info            *ui.Signal[string] // 顶栏文字：名字和分辨率
	name            string
	closed          bool
	hp              bool // 高性能会话：画面来自解码器，不用帧缓冲
	virtual         bool // 虚拟显示器会话：画面仍走 RFB 帧缓冲，但可改远端分辨率
	hpDiag          *hpDiag
	diag            *ui.Signal[string] // 高性能会话的诊断行，空串表示还没有

	hpHint    *ui.Signal[string] // 高性能会话收不到 UDP 的提示，空串表示无
	offeredAt time.Time          // 第一次看到 offer 已发出的时刻
	hintDone  bool               // 已收到过数据报，不再提示

	stats       *ui.Signal[statsText]
	frameCount  int
	lastBytes   uint64    // 上一次统计时的累计字节数
	startedAt   time.Time // 会话开始时间（c.Now()）
	cancelStats func()

	queue  *input.Queue            // 鼠标事件发送队列，由独立 goroutine 发送
	mask   uint8                   // 当前按下的鼠标键（Apple 掩码）
	fbSize *ui.Signal[image.Point] // 最近一次拿到的帧尺寸，零值表示还没有帧
	// layoutPx 是高性能会话里 Mac 最近一次布局的像素尺寸，零值表示还没有布局；只在主线程读写。
	layoutPx image.Point
	scrollX  float32 // 滚轮的小数余数（点）
	scrollY  float32

	cursorCache map[uint32]*cursorShape
	cursor      *ui.Signal[*cursorShape]
	ratio       *ui.Signal[float32]
	pointer     *ui.Signal[ui.Point] // 画面元素内的 DIP；离开时置为 (-1,-1)。

	preset *ui.Signal[input.Preset] // 修饰键预设
	// keys 是已按下的键：HID usage → 按下时发出的 keysym。抬起时用记下的 keysym，
	// 因为预设可能在按住期间被切换。
	keys    map[uint16]uint32
	img     ui.Element         // 画面元素，切换预设后把焦点还给它
	boxSize ui.Reader[ui.Size] // 画面元素的 DIP 尺寸

	lastClip clipKey // 上次同步的剪贴板内容，只在主线程读写
	// clipToMac / clipFromMac 是剪贴板两个方向的开关，属于 App；读 goroutine 也会读，所以用 atomic。
	clipToMac   *atomic.Bool
	clipFromMac *atomic.Bool
	clip        *latestSender[session.PasteboardContent] // 剪贴板发送 goroutine 的待发槽

	*fileTransfers
	dragOver *ui.Signal[bool] // 文件悬停在画面上，显示拖拽提示

	scaler    *latestSender[float64] // 缩放请求发送 goroutine 的待发槽
	scaleSel  ui.Reader[int]         // 缩放选择，属于 App
	effScale  float64                // Mac 报告的生效缩放系数，没收到过布局时为 1
	lastReq   float64                // 上一次请求的系数，初始 1 表示不发请求
	cancelFit func()                 // 适应窗口的防抖定时器
	onScale   func(int)              // 用户在顶栏改缩放后回调，用来保存到设备

	resizer    *latestSender[image.Point] // 高性能会话的分辨率请求待发槽；非高性能会话或 remote 不支持时为 nil
	lastResize image.Point                // 上一次放进 resizer 的尺寸，只在主线程读写
	hpResSel   ui.Reader[int]             // 高性能分辨率选择（hpResChoices 下标），属于 App
	onHPRes    func(int)                  // 用户在顶栏改分辨率后回调，用来保存到设备

	displays    []session.Display            // 最近一次布局里可选的显示器（镜像组只留第一块）
	displayN    *ui.Signal[int]              // len(displays)，供顶栏决定是否显示按钮
	curDisplay  *ui.Signal[uint32]           // 最近一次布局的当前显示器，0xffffffff 为全部
	haveLayout  bool                         // 是否收到过布局
	displayMove bool                         // 当前显示器变了，下一帧到达后重新计算缩放
	displayer   *latestSender[displayChoice] // 显示器选择发送 goroutine 的待发槽

	lastFrame  *image.RGBA // 标准会话正在显示的帧，供截图用；下一次取帧前不会被写
	shoot      func()      // 立即截一张图给设备卡片，并重新开始计时
	cancelShot func()
}

// displayChoice 是一次显示器选择。
type displayChoice struct {
	all bool
	id  uint32
}

// latestSender 把值交给独立 goroutine 发送，避免主线程压缩和写网络。
// 待发槽只保留最新的一个值，新值覆盖还没发出的旧值。
type latestSender[T any] struct {
	mu      sync.Mutex
	pending *T
	wake    chan struct{} // 容量 1
	done    chan struct{}
}

func newLatestSender[T any]() *latestSender[T] {
	return &latestSender[T]{wake: make(chan struct{}, 1), done: make(chan struct{})}
}

func (c *latestSender[T]) put(v T) {
	c.mu.Lock()
	c.pending = &v
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// run 依次发送待发的值，出错忽略（连接坏了读 goroutine 会走断开路径）；done 关闭后退出。
func (c *latestSender[T]) run(send func(T) error) {
	for {
		select {
		case <-c.done:
			return
		case <-c.wake:
		}
		if p := c.take(); p != nil {
			_ = send(*p)
		}
	}
}

// take 取走待发的值，没有时返回 nil。
func (c *latestSender[T]) take() *T {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.pending
	c.pending = nil
	return p
}

// pasteboardOf 取出更新里要同步的文本和图片；文本超限时只取图片。
func pasteboardOf(u session.Update) (string, []byte) {
	text := ""
	if u.Pasteboard != nil && !u.PasteboardTooLarge {
		text = *u.Pasteboard
	}
	return text, u.PasteboardPNG
}

// normClip 把 CRLF 换成 LF，仅用于比较。
func normClip(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// maxClipPNG 是同步的图片上限，比整条剪贴板的 16 MB 少一些，给文本和归档头部留余量。
const maxClipPNG = 15 << 20

// pngSignature 是 PNG 文件的开头 8 字节。
const pngSignature = "\x89PNG\r\n\x1a\n"

// clipKey 标识一次同步的剪贴板内容，用于防回环：文本已归一化换行，png 是图片的 sha256。
type clipKey struct {
	text string
	png  [32]byte // 没有图片时为零值
}

func newClipKey(text string, png []byte) clipKey {
	k := clipKey{text: normClip(text)}
	if len(png) > 0 {
		k.png = sha256.Sum256(png)
	}
	return k
}

// localPNG 读本地剪贴板里的图片。没有 PNG 表示、读取失败、不是 PNG 或超过上限时返回 nil。
func localPNG(c *ui.Context) []byte {
	cb := c.Clipboard()
	if !slices.Contains(cb.Formats(), transfer.PNG) {
		return nil // 不读，避免每次激活都转码位图
	}
	png, err := cb.Data(transfer.PNG).Read(transfer.PNG)
	if err != nil || len(png) > maxClipPNG || !bytes.HasPrefix(png, []byte(pngSignature)) {
		return nil
	}
	return png
}

// pushLocal 读本地剪贴板的文本和图片，与上次同步的内容不同就交给发送 goroutine。
func (a *activeSession) pushLocal(c *ui.Context) {
	if a.closed || !a.clipToMac.Load() {
		return
	}
	content := session.PasteboardContent{Text: c.Clipboard().Text(), PNG: localPNG(c)}
	if content.Text == "" && content.PNG == nil {
		return
	}
	if k := newClipKey(content.Text, content.PNG); k != a.lastClip {
		a.lastClip = k
		a.clip.put(content)
	}
}

// pullRemote 把 Mac 发来的文本和图片写入本地剪贴板，与上次同步的内容相同或都为空则跳过。
// 只有文本时用 SetText；有图片时文本和 PNG 一起写入。
func (a *activeSession) pullRemote(c *ui.Context, text string, png []byte) {
	if a.closed || !a.active.Peek() || !a.clipFromMac.Load() || (text == "" && len(png) == 0) {
		return
	}
	k := newClipKey(text, png)
	if k == a.lastClip {
		return
	}
	a.lastClip = k
	if len(png) == 0 {
		c.Clipboard().SetText(text)
		return
	}
	reps := []transfer.Representation{transfer.Bytes(transfer.PNG, png)}
	if text != "" {
		reps = append([]transfer.Representation{transfer.Bytes(transfer.Text, []byte(text))}, reps...)
	}
	c.Clipboard().SetData(transfer.New(transfer.NewItem(reps...)))
}

// bindClipboard 在会话开始和窗口重新激活时把本地剪贴板推给 Mac。
// 窗口不在前台时不推送，避免把用户在别处复制的内容（如密码）发给 Mac。
func (a *activeSession) bindClipboard() {
	c := ui.Current()
	active := c.WindowActive()
	ui.Effect(func() {
		a.clipboardActive.Store(active.Get())
		if active.Peek() {
			a.pushLocal(c)
		}
	})
}

// hookKey 把钩子拦下的按键按普通按键的方式发给 Mac，与 bindKeyboard 的发送路径一致。
// 只在主线程调用。
func (a *activeSession) hookKey(usage uint16, down bool) {
	if !down {
		if keysym, held := a.keys[usage]; held {
			delete(a.keys, usage)
			a.queue.Key(keysym, false)
		}
		return
	}
	keysym, ok := input.KeysymShift(usage, a.preset.Peek(), a.shiftHeld())
	if !ok {
		return
	}
	if old, held := a.keys[usage]; held {
		a.queue.Key(old, false)
	}
	a.queue.Key(keysym, true)
	a.keys[usage] = keysym
}

// shiftHeld 报告左或右 Shift 当前是否按住。Mac 端修饰键跟随 keysym，
// 按住 Shift 时字符键要发带 Shift 的 keysym。
func (a *activeSession) shiftHeld() bool {
	_, l := a.keys[0xe1]
	_, r := a.keys[0xe5]
	return l || r
}

// ready 报告会话能不能接收被拦截的按键：未关闭、窗口激活、画面有焦点、已有帧。
func (a *activeSession) ready(active ui.Reader[bool]) bool {
	return !a.closed && active.Peek() && a.img.Focused() && a.fbSize.Peek().X != 0
}

func (a *activeSession) close() {
	if !a.closed {
		a.closed = true
		a.view.selectMode(normalWindow)
		a.cancelStats()
		if a.cancelShot != nil {
			a.cancelShot()
			a.cancelShot = nil
		}
		if a.cancelFit != nil {
			a.cancelFit()
			a.cancelFit = nil
		}
		// 会话关闭时只清表、不补发抬起：队列随即关闭，连接也要断了，
		// Mac 会在会话结束时自己释放按键。
		clear(a.keys)
		a.queue.Close()
		a.fileTransfers.close()
		a.dragOver.Set(false)
		close(a.clip.done)
		close(a.scaler.done)
		if a.resizer != nil {
			close(a.resizer.done)
		}
		close(a.displayer.done)
		_ = a.remote.Close()
	}
}

// statsText 是最近一次统计的五项文字，空串表示还没有统计值。
type statsText struct{ fps, latency, speed, duration, memory string }

// showStats 是顶栏统计项的显示开关，按窗口保存，新的窗口从用户偏好初始化。
type showStats struct{ fps, latency, speed, duration, memory, debug *ui.Signal[bool] }

// headerText 拼出顶栏文字：隐藏的项连同前面的分隔符一起省略。
func headerText(info string, st statsText, show showStats) string {
	if st.fps == "" {
		return info
	}
	var b strings.Builder
	b.WriteString(info)
	if show.fps.Get() {
		b.WriteString(" · " + st.fps)
	}
	if show.latency.Get() {
		b.WriteString(" · " + st.latency)
	}
	if show.speed.Get() {
		b.WriteString(" · " + st.speed)
	}
	if show.duration.Get() {
		b.WriteString(" · " + st.duration)
	}
	if show.memory.Get() {
		b.WriteString(" · " + st.memory)
	}
	return b.String()
}

func formatSpeed(n uint64) string {
	switch {
	case n < 1024:
		return locales.StatSpeed(fmt.Sprintf("%d B/s", n))
	case n < 1024*1024:
		return locales.StatSpeed(fmt.Sprintf("%.1f KB/s", float64(n)/1024))
	}
	return locales.StatSpeed(fmt.Sprintf("%.1f MB/s", float64(n)/(1024*1024)))
}

// formatDuration 把连接时长按整秒向下取整：不足 1 小时为 MM:SS，否则为 H:MM:SS。
func formatDuration(d time.Duration) string {
	sec := int64(d / time.Second)
	if sec < 0 {
		sec = 0
	}
	if sec < 3600 {
		return locales.StatDuration(fmt.Sprintf("%02d:%02d", sec/60, sec%60))
	}
	return locales.StatDuration(fmt.Sprintf("%d:%02d:%02d", sec/3600, sec%3600/60, sec%60))
}

// formatMemory 用 1024 进制显示字节数，B 为整数，其余一位小数。
func formatMemory(n uint64) string {
	switch {
	case n < 1<<10:
		return locales.StatMemory(fmt.Sprintf("%d B", n))
	case n < 1<<20:
		return locales.StatMemory(fmt.Sprintf("%.1f KB", float64(n)/(1<<10)))
	case n < 1<<30:
		return locales.StatMemory(fmt.Sprintf("%.1f MB", float64(n)/(1<<20)))
	}
	return locales.StatMemory(fmt.Sprintf("%.1f GB", float64(n)/(1<<30)))
}

// memoryUsage 返回本进程中 Go 运行时当前占用的内存：向操作系统申请的总量减去已归还的部分。
// 只覆盖 Go 堆和运行时，不含显卡驱动、系统 UI 库在 Go 之外分配的内存。
// 不用 runtime.ReadMemStats（会 stop-the-world）。测试中替换它。
var memoryUsage = func() uint64 {
	samples := []metrics.Sample{
		{Name: "/memory/classes/total:bytes"},
		{Name: "/memory/classes/heap/released:bytes"},
	}
	metrics.Read(samples)
	if samples[0].Value.Kind() != metrics.KindUint64 || samples[1].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	total, released := samples[0].Value.Uint64(), samples[1].Value.Uint64()
	if released > total {
		return 0
	}
	return total - released
}

func (a *activeSession) startStats(c *ui.Context) {
	a.startedAt = c.Now()
	a.lastBytes, _ = a.remote.BytesRead()
	a.refreshDiag(a.startedAt)
	var tick func()
	tick = func() {
		if a.closed {
			return
		}
		latency := "--"
		if rtt, ok := a.remote.RTT(); ok {
			if rtt < time.Millisecond {
				latency = "<1 ms"
			} else {
				latency = fmt.Sprintf("%d ms", rtt.Round(time.Millisecond).Milliseconds())
			}
		}
		speed := locales.StatSpeed("--")
		if n, ok := a.remote.BytesRead(); ok {
			speed = formatSpeed(n - a.lastBytes)
			a.lastBytes = n
		}
		a.stats.Set(statsText{
			fps:      locales.StatFps(a.frameCount),
			latency:  locales.StatLatency(latency),
			speed:    speed,
			duration: formatDuration(c.Now().Sub(a.startedAt)),
			memory:   formatMemory(memoryUsage()),
		})
		a.frameCount = 0
		a.refreshDiag(c.Now())
		a.cancelStats = c.After(time.Second, tick)
	}
	a.cancelStats = c.After(time.Second, tick)
}

// statsMenuButton 是顶栏的统计项显示菜单。
func (a *activeSession) statsMenuButton(show showStats, settings *profiles.Settings, persist func()) {
	a.view.menuButton(locales.MenuStatus(), func(m *ui.Menu) {
		toggle := func(name string, sig *ui.Signal[bool], preference *bool) {
			m.Item(name).Checked(sig.Peek()).OnClick(func() {
				sig.Set(!sig.Peek())
				*preference = sig.Peek()
				persist()
				a.img.Focus()
			})
		}
		toggle(locales.MenuFps(), show.fps, &settings.ShowFPS)
		toggle(locales.MenuLatency(), show.latency, &settings.ShowLatency)
		toggle(locales.MenuSpeed(), show.speed, &settings.ShowSpeed)
		toggle(locales.MenuDuration(), show.duration, &settings.ShowDuration)
		toggle(locales.MenuMemory(), show.memory, &settings.ShowMemory)
		if a.hp {
			toggle(locales.MenuDebug(), show.debug, &settings.ShowDebug) // 控制高性能会话顶栏下面的诊断行
		}
	})
}

// inputMenuButton 是顶栏的输入设置菜单。
func (a *activeSession) inputMenuButton(systemKeys *ui.Signal[bool], setKeys func(bool), settings *profiles.Settings, persist func()) {
	a.view.menuButton(locales.MenuInput(), func(m *ui.Menu) {
		m.Item(locales.ForwardSystemKeys()).Checked(systemKeys.Peek()).OnClick(func() {
			setKeys(!systemKeys.Peek())
			a.img.Focus()
		})
		m.Item(locales.ReverseScroll()).Checked(settings.ReverseScroll).OnClick(func() {
			settings.ReverseScroll = !settings.ReverseScroll
			persist()
			a.img.Focus()
		})
		m.Submenu(locales.Clipboard(), func(m *ui.Menu) {
			m.Item(locales.ClipToMac()).Checked(a.clipToMac.Load()).OnClick(func() {
				on := !a.clipToMac.Load()
				a.clipToMac.Store(on)
				settings.ClipboardToMac = on
				persist()
				a.img.Focus()
			})
			m.Item(locales.ClipFromMac()).Checked(a.clipFromMac.Load()).OnClick(func() {
				on := !a.clipFromMac.Load()
				a.clipFromMac.Store(on)
				settings.ClipboardFromMac = on
				persist()
				a.img.Focus()
			})
		})
	})
}

// displayMenuButton 是顶栏的显示器选择菜单，当前显示器打勾；勾选以 Mac 回来的布局为准。
func (a *activeSession) displayMenuButton() {
	a.view.menuButton(locales.MenuDisplay(), func(m *ui.Menu) {
		cur := a.curDisplay.Peek()
		for i, d := range a.displays {
			label := locales.DisplayItem(i+1, d.Points.Dx(), d.Points.Dy())
			if d.Main {
				label = locales.DisplayItemMain(i+1, d.Points.Dx(), d.Points.Dy())
			}
			m.Item(label).Checked(cur == d.ID).OnClick(func() {
				a.displayer.put(displayChoice{id: d.ID})
				a.img.Focus()
			})
		}
		m.Item(locales.AllDisplays()).Checked(cur == allDisplays).OnClick(func() {
			a.displayer.put(displayChoice{all: true})
			a.img.Focus()
		})
	})
}

const allDisplays = 0xffffffff

// selectableDisplays 去掉镜像组里除第一块以外的成员：同组记录的点边界左上角相同。
func selectableDisplays(all []session.Display) []session.Display {
	var out []session.Display
	for _, d := range all {
		if d.Mirror && slices.ContainsFunc(out, func(o session.Display) bool {
			return o.Mirror && o.Points.Min == d.Points.Min
		}) {
			continue
		}
		out = append(out, d)
	}
	return out
}

// 缩放选项：前三项是固定系数，最后一项按窗口大小计算。
var scaleChoices = []struct {
	label  func() string
	factor float64
}{
	{func() string { return "100%" }, 1},
	{func() string { return "75%" }, 0.75},
	{func() string { return "50%" }, 0.5},
	{locales.ScaleFit, 0},
}

const scaleFit = 3

// scaleMenuButton 是顶栏的缩放选择菜单，当前选中的项打勾。
func (a *activeSession) scaleMenuButton(sel *ui.Signal[int]) {
	a.view.menuButton(locales.Scale(), func(m *ui.Menu) {
		for i, ch := range scaleChoices {
			m.Item(ch.label()).Checked(sel.Peek() == i).OnClick(func() {
				sel.Set(i)
				if a.onScale != nil {
					a.onScale(i)
				}
				a.applyScale()
				a.img.Focus()
			})
		}
	})
}

// 高性能分辨率选项：第一项跟随窗口，其余为固定分辨率。下标保存在设备的 HPResolution 里。
var hpResChoices = []struct {
	label func() string
	size  image.Point
}{
	{locales.FollowWindow, image.Point{}},
	{func() string { return "3840×2160" }, image.Pt(3840, 2160)},
	{func() string { return "2560×1440" }, image.Pt(2560, 1440)},
	{func() string { return "1920×1080" }, image.Pt(1920, 1080)},
	{func() string { return "1600×900" }, image.Pt(1600, 900)},
	{func() string { return "1280×720" }, image.Pt(1280, 720)},
}

// hpResIndex 把保存的下标限制在选项范围内，越界归 0（跟随窗口）。
func hpResIndex(i int) int {
	if i < 0 || i >= len(hpResChoices) {
		return 0
	}
	return i
}

// hpResMenuButton 是高性能会话顶栏的分辨率菜单，当前选中的项打勾。
func (a *activeSession) hpResMenuButton(sel *ui.Signal[int]) {
	a.view.menuButton(locales.Resolution(), func(m *ui.Menu) {
		for i, ch := range hpResChoices {
			m.Item(ch.label()).Checked(sel.Peek() == i).OnClick(func() {
				sel.Set(i)
				if a.onHPRes != nil {
					a.onHPRes(i)
				}
				a.applyHPRes()
				a.img.Focus()
			})
		}
	})
}

// applyHPRes 按当前选择立即请求分辨率：跟随窗口时按元素尺寸计算，否则请求固定尺寸。只在主线程调用。
func (a *activeSession) applyHPRes() {
	if a.closed || a.resizer == nil {
		return
	}
	sel := hpResIndex(a.hpResSel.Peek())
	if sel == 0 {
		a.fitHP()
		return
	}
	target := hpResChoices[sel].size
	if target == a.lastResize {
		return
	}
	a.lastResize = target
	a.resizer.put(target)
}

// requestScale 请求系数 f，与上一次请求相同则不发。只在主线程调用。
func (a *activeSession) requestScale(f float64) {
	// 高性能会话里缩放的行为未验证（留给 4c），虚拟显示器会话改用分辨率，都不发请求。
	if a.closed || a.canResize() || f == a.lastReq {
		return
	}
	a.lastReq = f
	a.scaler.put(f)
}

// applyScale 按当前选择请求缩放；适应窗口立即计算。
func (a *activeSession) applyScale() {
	if a.closed {
		return
	}
	if sel := a.scaleSel.Peek(); sel == scaleFit {
		a.fitNow()
	} else {
		a.requestScale(scaleChoices[sel].factor)
	}
}

// fitNow 按画面元素尺寸算出适应窗口的系数并请求。
// 系数 = min(1, 元素宽×DPI/原始宽, 元素高×DPI/原始高)，原始尺寸 = 当前帧尺寸 / 生效系数。
func (a *activeSession) fitNow() {
	box, fb := a.boxSize.Peek(), a.fbSize.Peek()
	if a.closed || fb.X == 0 || fb.Y == 0 || box.Width <= 0 || box.Height <= 0 {
		return
	}
	eff := a.effScale
	if eff <= 0 {
		eff = 1
	}
	dpi := 1.0
	if a.window != nil {
		if d := windowDPIScale(a.window.NativeHandle()); d > 0 {
			dpi = d
		}
	}
	w, h := math.Round(float64(fb.X)/eff), math.Round(float64(fb.Y)/eff)
	f := min(1, float64(box.Width)*dpi/w, float64(box.Height)*dpi/h)
	f = math.Round(min(1, max(0.1, f))*100) / 100
	a.requestScale(f)
}

// hpResizeDebounce 是高性能会话里窗口尺寸变化后的防抖时间。
const hpResizeDebounce = 800 * time.Millisecond

// hpTarget 把元素尺寸（点）换算成请求的像素尺寸：乘 DPI 比例、四舍五入、向下对齐到 8，再限制范围。
func hpTarget(w, h, dpi float64) image.Point {
	snap := func(v float64, lo, hi int) int {
		return min(hi, max(lo, int(math.Round(v*dpi))/8*8))
	}
	return image.Pt(snap(w, 640, 3840), snap(h, 480, 2160))
}

// fitHP 按画面元素尺寸请求 Mac 输出同样大小的分辨率。1x：像素=点（乘窗口 DPI 比例后取像素）；
// 2x（HiDPI）留待以后。目标向下对齐到 8 的倍数，并限制在 640×480 到 3840×2160。
func (a *activeSession) fitHP() {
	if a.closed || a.resizer == nil || a.boxSize == nil { // boxSize 在画面元素创建（bindScale）后才有
		return
	}
	box := a.boxSize.Peek()
	if box.Width <= 0 || box.Height <= 0 {
		return
	}
	dpi := 1.0
	if a.window != nil {
		if d := windowDPIScale(a.window.NativeHandle()); d > 0 {
			dpi = d
		}
	}
	target := hpTarget(float64(box.Width), float64(box.Height), dpi)
	if target == a.lastResize {
		return
	}
	a.lastResize = target
	a.resizer.put(target)
}

// bindScale 监听画面元素尺寸：高性能会话和虚拟显示器会话防抖 800 ms 后请求分辨率；
// 标准会话在选择适应窗口时防抖 500 ms 后重新计算缩放。
func (a *activeSession) bindScale() {
	c := ui.Current()
	a.boxSize = a.img.Size()
	ui.Effect(func() {
		size := a.boxSize.Get()
		if a.canResize() {
			if a.closed || a.resizer == nil || size.Width <= 0 {
				return
			}
			if a.cancelFit != nil {
				a.cancelFit()
			}
			if hpResIndex(a.hpResSel.Peek()) != 0 {
				return // 固定分辨率：窗口尺寸变化不再请求
			}
			a.cancelFit = c.After(hpResizeDebounce, a.fitHP)
			return
		}
		if a.closed || size.Width <= 0 || a.scaleSel.Peek() != scaleFit {
			return
		}
		if a.cancelFit != nil {
			a.cancelFit()
		}
		a.cancelFit = c.After(500*time.Millisecond, a.fitNow)
	})
}

// App 返回使用 dial 建立连接、用 store 保存设备的根视图。
// store.Load 在这里同步调用一次（配置文件很小）；其余存储调用都在后台 goroutine。
func app(dial Dialer, store Store, main mainWindow, open openSessionWindow, createTray func() (systemTray, error)) func() {
	return func() {
		c := ui.Current()

		data, loadErr := store.Load()
		if loadErr != nil {
			data = profiles.Data{Settings: profiles.DefaultSettings()}
		}
		settings := data.Settings
		list := ui.NewSignalFunc(slices.Clone(data.Profiles), nil)
		query := ui.NewSignal("")
		sel := ui.NewSignal("") // 网格里选中的设备 ID
		editing := ui.NewSignal[*editForm](nil)
		asking := ui.NewSignal[*askForm](nil)
		deleting := ui.NewSignal("") // 等待确认删除的设备 ID
		settingsOpen := ui.NewSignal(false)
		errText := ui.NewSignal("")
		entries := make(map[string]*connectionEntry)

		changed := ui.NewSignal(0)
		notify := func() { changed.Set(changed.Peek() + 1) }
		// shots 是设备最近一次会话的截图，断开后保留到应用退出或设备被删除；failed 记录上一次连接失败或意外断开的设备。
		// 两者变化后用 notify 通知卡片。
		homeCtx := c // 截图定时器挂在主窗口上：会话窗口最小化时不处理自己的定时器和投递
		shots := make(map[string]*ui.Bitmap)
		failed := make(map[string]bool)
		remove := func(id string) { delete(entries, id); notify() }
		var prompts []*askForm
		nextPrompt := func() {
			if asking.Peek() == nil && len(prompts) > 0 {
				asking.Set(prompts[0])
				prompts = prompts[1:]
			}
		}
		showHome := func() {
			main.Show()
			if main.IsMinimized() {
				main.Restore()
			}
			main.Focus()
		}
		ui.Watch(asking.Get, func(now, prev *askForm) {
			if prev != nil && !prev.submitted {
				remove(prev.p.ID)
			}
			if now == nil {
				nextPrompt()
			}
		})
		transfer := ui.NewSignal[*homeFileTransfer](nil)
		closeTransfer := func(a *homeFileTransfer) {
			transfer.Set(nil)
			a.close()
		}
		ui.Watch(func() *homeFileTransfer {
			if a := transfer.Get(); a != nil && !a.fileTransferOpen.Get() && a.pending == 0 {
				return a
			}
			return nil
		}, func(a, _ *homeFileTransfer) {
			if a != nil && transfer.Peek() == a {
				closeTransfer(a)
				errText.Set("")
			}
		})
		systemKeys := ui.NewSignal(false)
		clipToMac, clipFromMac := &atomic.Bool{}, &atomic.Bool{}
		clipToMac.Store(settings.ClipboardToMac)
		clipFromMac.Store(settings.ClipboardFromMac)
		var filter winhook.Filter
		var uninstallHook func()

		// 后台写盘：只保留最新的一份，退出前把最后一份写出去。读取失败时整次运行都不写，
		// 避免覆盖用户的坏文件。
		saver := newLatestSender[profiles.Data]()
		saverDone := make(chan struct{})
		go func() {
			defer close(saverDone)
			for {
				select {
				case <-saver.done:
					if d := saver.take(); d != nil {
						_ = store.Save(*d)
					}
					return
				case <-saver.wake:
				}
				if d := saver.take(); d != nil {
					_ = store.Save(*d)
				}
			}
		}()
		persist := func() {
			if loadErr != nil {
				return
			}
			saver.put(profiles.Data{Version: 1, Profiles: slices.Clone(list.Peek()), Settings: settings})
		}
		setCloseAction := func(action string) {
			if settings.CloseAction != action {
				settings.CloseAction = action
				persist()
			}
		}
		// 机密操作量小，各起一个 goroutine；错误忽略，密码不进任何错误信息。
		setSecret := func(id, pw string) { go func() { _ = store.SetPassword(id, pw) }() }
		delSecret := func(id string) { go func() { _ = store.DeletePassword(id) }() }
		update := func(id string, fn func(*profiles.Profile)) {
			next := slices.Clone(list.Peek())
			for i := range next {
				if next[i].ID == id {
					fn(&next[i])
					list.Set(next)
					persist()
					return
				}
			}
		}
		find := func(id string) (profiles.Profile, bool) {
			for _, p := range list.Peek() {
				if p.ID == id {
					return p, true
				}
			}
			return profiles.Profile{}, false
		}
		shown := ui.NewMemoFunc(func() []profiles.Profile {
			q := strings.ToLower(strings.TrimSpace(query.Get()))
			all := list.Get()
			if q == "" {
				return all
			}
			var out []profiles.Profile
			for _, p := range all {
				if matchProfile(p, q) {
					out = append(out, p)
				}
			}
			return out
		}, slices.Equal)

		dialCtx, cancelDial := context.WithCancel(context.Background())
		viewGone := false
		// coverOn 报告设备是否用截图作封面。
		coverOn := func(id string) bool {
			p, ok := find(id)
			return ok && !p.NoShotCover
		}
		// 读取配置失败时这次运行什么都不写盘，截图也一样。
		shotFiles, _ := store.(shotStore)
		if loadErr != nil {
			shotFiles = nil
		}
		shotW := newShotWriter(shotFiles)
		if shotFiles != nil {
			// 读回上次运行留下的截图；这期间已经有新截图的设备不覆盖。
			for _, p := range data.Profiles {
				if p.NoShotCover {
					continue
				}
				go func() {
					b, _ := shotFiles.LoadShot(p.ID)
					img := decodeShot(b)
					if img == nil {
						return
					}
					c.Post(func() {
						if viewGone || shots[p.ID] != nil || !coverOn(p.ID) {
							return
						}
						shots[p.ID] = ui.NewBitmap(img)
						notify()
					})
				}()
			}
		}
		// onSystemKey 是低级钩子的回调，由 Windows 在安装钩子的主线程上同步调用，
		// 所以可以直接读写 a.keys 和 a.queue。不满足条件时立刻放行，不调用 filter.Handle。
		onSystemKey := func(ev winhook.Event) (uint16, bool) {
			var a *activeSession
			for _, e := range entries {
				if candidate := e.session; candidate != nil && candidate.ready(candidate.active) && ourWindowForeground(candidate.window.NativeHandle()) {
					a = candidate
					break
				}
			}
			if !systemKeys.Peek() || a == nil {
				// 之前拦下过按下的键，抬起仍要处理掉，否则表里留着旧记录。
				if !ev.Down && filter.Pending(ev.VK) {
					filter.Handle(ev)
					return 0, true
				}
				return 0, false
			}
			usage, swallow := filter.Handle(ev)
			if swallow {
				a.hookKey(usage, ev.Down)
			}
			return usage, swallow
		}
		setSystemKeys := func(on bool) {
			if on == systemKeys.Peek() {
				return
			}
			if on {
				un, err := installSystemKeys(onSystemKey)
				if err != nil {
					return
				}
				uninstallHook = un
			} else if uninstallHook != nil {
				uninstallHook()
				uninstallHook = nil
			}
			systemKeys.Set(on)
		}
		// applyKeys 切换系统键并保存偏好。
		applyKeys := func(on bool) {
			setSystemKeys(on)
			if systemKeys.Peek() == on && settings.SystemKeys != on {
				settings.SystemKeys = on
				persist()
			}
		}
		// autoKeys 记录切到"Mac 键位"时自动开启系统键之前的状态；nil 表示没有自动开启过。
		var autoKeys *bool
		// userSetKeys 是顶栏开关的处理：用户手动改过就不再按预设恢复。
		userSetKeys := func(on bool) {
			autoKeys = nil
			applyKeys(on)
		}
		// presetKeys 在预设切换后调用：toPC 为 true 表示切到"Mac 键位"。
		presetKeys := func(toPC bool) {
			if toPC {
				prev := settings.SystemKeys
				applyKeys(true)
				if autoKeys == nil && systemKeys.Peek() {
					autoKeys = &prev
				}
			} else if autoKeys != nil {
				prev := *autoKeys
				autoKeys = nil
				applyKeys(prev)
			}
		}
		confirmQuit := ui.NewSignal(noClosePrompt)

		sessionCount := func() int {
			changed.Get()
			n := 0
			for _, e := range entries {
				if e.connected() {
					n++
				}
			}
			return n
		}
		hasConnections := func() bool { return sessionCount() > 0 || transfer.Get() != nil }
		quitting := false
		prepareQuit := func() {
			quitting = true
			cancelDial()
		}
		quit := func() {
			prepareQuit()
			main.Close()
		}
		var tray systemTray
		var offClose func()
		if main != nil {
			if t, err := createTray(); err == nil {
				tray = t
			}
			offClose = main.OnClose(func(ev *mygo.CloseEvent) {
				if quitting {
					return
				}
				if tray != nil {
					switch settings.CloseAction {
					case profiles.CloseActionTray:
						ev.PreventDefault()
						main.Hide()
						return
					case profiles.CloseActionQuit:
						if !hasConnections() {
							prepareQuit()
							return
						}
					}
					ev.PreventDefault()
					confirmQuit.Set(chooseHideOrQuit)
				} else if hasConnections() {
					ev.PreventDefault()
					confirmQuit.Set(confirmDisconnect)
				}
			})
		}
		ui.OnCleanup(func() {
			viewGone = true
			if tray != nil {
				tray.Destroy()
			}
			if offClose != nil {
				offClose()
			}
			if uninstallHook != nil {
				uninstallHook()
				uninstallHook = nil
			}
			cancelDial()
			for id, e := range entries {
				e.close()
				delete(entries, id)
				if e.window != nil {
					e.window.Close()
				}
			}
			if a := transfer.Peek(); a != nil {
				closeTransfer(a)
			}
			shotW.close()
			close(saver.done)
			select { // 等最后一次写盘完成，最多 2 秒
			case <-saverDone:
			case <-time.After(2 * time.Second):
			}
		})

		start := func(r Remote, dec videoDecoder, p profiles.Profile, w sessionWindow, entry *connectionEntry) {
			c := ui.Current()
			scaleSel := ui.NewSignal(p.Scale)
			hpResSel := ui.NewSignal(hpResIndex(p.HPResolution))
			show := showStats{ui.NewSignal(settings.ShowFPS), ui.NewSignal(settings.ShowLatency), ui.NewSignal(settings.ShowSpeed), ui.NewSignal(settings.ShowDuration), ui.NewSignal(settings.ShowMemory), ui.NewSignal(settings.ShowDebug)}
			src, isHP := r.(videoSource)
			if !isHP && dec != nil {
				dec.Close()
				dec = nil
			}
			hp := isHP && dec != nil
			virtual := !hp && p.Adaptive && p.VirtualDisplay && !p.HighPerformance
			startPreset := input.PresetPC
			if settings.CtrlAsCommand {
				startPreset = input.PresetMac
			}
			a := &activeSession{
				view: newSessionView(c, w.SetFullScreen), window: w, active: c.WindowActive(),
				remote:      r,
				hp:          hp,
				virtual:     virtual,
				hpDiag:      &hpDiag{},
				diag:        ui.NewSignal(""),
				hpHint:      ui.NewSignal(""),
				stats:       ui.NewSignal(statsText{}),
				bitmap:      ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1))),
				queue:       input.NewQueue(r),
				clip:        newLatestSender[session.PasteboardContent](),
				scaler:      newLatestSender[float64](),
				displayer:   newLatestSender[displayChoice](),
				displayN:    ui.NewSignal(0),
				curDisplay:  ui.NewSignal(uint32(0)),
				scaleSel:    scaleSel,
				hpResSel:    hpResSel,
				effScale:    1,
				lastReq:     1,
				preset:      ui.NewSignal(startPreset),
				clipToMac:   clipToMac,
				clipFromMac: clipFromMac,
				keys:        map[uint16]uint32{},
				fbSize:      ui.NewSignal(image.Point{}),
				cursorCache: make(map[uint32]*cursorShape),
				cursor:      ui.NewSignal[*cursorShape](nil),
				ratio:       ui.NewSignal(float32(1)),
				pointer:     ui.NewSignal(ui.Point{X: -1, Y: -1}),
				dragOver:    ui.NewSignal(false),
				onScale:     func(i int) { update(p.ID, func(q *profiles.Profile) { q.Scale = i }) },
				onHPRes:     func(i int) { update(p.ID, func(q *profiles.Profile) { q.HPResolution = i }) },
			}
			entry.session = a
			if p.ViewMode >= 0 && p.ViewMode <= int(fullscreen) {
				a.view.selectMode(viewMode(p.ViewMode))
			}
			sender, _ := fileTransferSupported(r)
			a.fileTransfers = newFileTransfers(c, r, sender, fileUploadTargetDir(p.User), false)
			if startPreset == input.PresetPC {
				presetKeys(true)
			} else {
				// Ctrl→⌘ 下系统键就是用户自己的选择，不自动开启。
				autoKeys = nil
				applyKeys(settings.SystemKeys)
			}
			reportDisconnect := func(err error) {
				c.Post(func() {
					if a.closed {
						return
					}
					errText.Set(locales.ConnectionLost(p.Title() + " · " + err.Error()))
					failed[p.ID] = true
					notify()
					w.Close()
				})
			}
			go func() {
				if err := a.queue.Run(); err != nil {
					reportDisconnect(err)
				}
			}()
			go a.clip.run(r.SendPasteboard)
			go a.scaler.run(r.SetServerScaling)
			if rs, ok := r.(hpResizer); ok && (hp || virtual) {
				a.resizer = newLatestSender[image.Point]()
				go a.resizer.run(func(p image.Point) error { return rs.ResizeDisplay(p.X, p.Y) })
				a.applyHPRes() // 固定分辨率在首个应答时就生效；跟随窗口时元素尺寸未到，自然跳过
			}
			go a.displayer.run(func(d displayChoice) error { return r.SetDisplay(d.all, d.id) })
			init := r.ServerInit()
			a.name = p.Title()
			a.info = ui.NewSignal(fmt.Sprintf("%s %d×%d", a.name, init.Width, init.Height))
			a.startStats(c)
			ex := frames.NewExchange()
			take := func() {
				if a.closed {
					return
				}
				if f := ex.Take(); f != nil {
					first := a.fbSize.Peek().X == 0
					a.bitmap.Update(f)
					a.lastFrame = f
					a.frameCount++
					a.fbSize.Set(f.Rect.Size())
					a.info.Set(fmt.Sprintf("%s %d×%d", a.name, f.Rect.Dx(), f.Rect.Dy()))
					if first || a.displayMove {
						a.displayMove = false
						a.applyScale()
					}
					if first {
						a.shoot()
					}
				}
			}
			// grab 先取走还没显示的帧再截图，会话窗口最小化时截图也是最新的。
			grab := func() *image.RGBA { take(); return thumbRGBA(a.lastFrame) }
			if hp {
				// 解码 goroutine 独占解码器；channel 关闭（Remote 关闭）后释放它并退出。
				slot := &latestFrame{}
				takeVideo := func() {
					if a.closed {
						return
					}
					if size := slot.show(a.bitmap); size != (image.Point{}) {
						if a.fbSize.Peek().X == 0 {
							defer a.shoot()
						}
						a.frameCount++
						// 4b 里解码尺寸等于布局像素尺寸；4c 降分辨率后鼠标坐标换算要另行处理。
						a.fbSize.Set(size)
						a.info.Set(fmt.Sprintf("%s %d×%d", a.name, size.X, size.Y))
					}
				}
				grab = func() *image.RGBA { takeVideo(); return slot.thumb() }
				diag := a.hpDiag
				hwi, _ := dec.(hwInfoer)
				go func() {
					defer dec.Close()
					for unit := range src.Video() {
						diag.calls.Add(1)
						frame, err := dec.DecodeYUV(hpmedia.AnnexB(unit), slot.writable())
						if hwi != nil {
							diag.setMethod(methodText(hwi))
						}
						if err != nil {
							diag.errs.Add(1)
							diag.setErr(err)
							src.RequestKeyframe()
							continue
						}
						if frame != (decode.VideoFrame{}) {
							diag.images.Add(1)
							if slot.put(frame) {
								c.Post(takeVideo)
							}
						}
					}
				}()
			}
			a.startShots(homeCtx, func() *image.RGBA { return grab() }, func(img *image.RGBA) {
				if entries[p.ID] == entry && coverOn(p.ID) {
					shots[p.ID] = ui.NewBitmap(img)
					shotW.put(p.ID, img)
					notify()
				}
			})
			if as, ok := r.(audioSource); ok && hp {
				go runAudio(as.Audio(), a.hpDiag)
			}
			go func() {
				for {
					u, err := r.ReadUpdate()
					if err != nil {
						reportDisconnect(err)
						return
					}
					if slices.Contains(u.MiscStatus, 2) && a.clipboardActive.Load() && clipFromMac.Load() {
						// Mac 剪贴板变化，请求内容；Mac 不接受时出错，忽略。
						_ = r.FetchPasteboard()
					}
					if len(u.FileCopy) > 0 {
						a.files.deliver(u.FileCopy)
					}
					if text, png := pasteboardOf(u); text != "" || len(png) > 0 {
						c.Post(func() { a.pullRemote(c, text, png) })
					}
					if len(u.Cursors) > 0 || u.Layout != nil {
						c.Post(func() { a.updateCursor(u.Cursors, u.Layout) })
					}
					if !hp && (len(u.Rects) > 0 || u.Resized) {
						fb := r.Framebuffer()
						dirty := u.Rects
						if u.Resized {
							// 尺寸变化后整帧都要同步，不改动 u.Rects 的底层数组
							dirty = append(dirty[:len(dirty):len(dirty)], fb.Rect)
						}
						if ex.Publish(fb, dirty) {
							c.Post(take)
						}
					}
				}
			}()
			ui.Effect(func() { w.SetTitle(headerText(a.info.Get(), a.stats.Get(), show)) })
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				a.view.toolbar(func() {
					ui.Spacer()
					a.viewMenuButton()
					if a.canResize() {
						a.hpResMenuButton(hpResSel)
					} else { // 高性能会话里缩放和显示器切换的行为未验证，留给 4c；虚拟显示器会话改用分辨率菜单
						ui.Show(func() bool { return a.displayN.Get() > 1 }, func() { a.displayMenuButton() })
						a.scaleMenuButton(scaleSel)
					}
					a.statsMenuButton(show, &settings, persist)
					a.inputMenuButton(systemKeys, userSetKeys, &settings, persist)
					a.fileMenuButton(c)
					a.presetButton(func(toPC bool) {
						settings.CtrlAsCommand = !toPC
						presetKeys(toPC)
						persist()
					})

					ui.Button(locales.Disconnect()).OnClick(w.Close)
				})
				ui.Column().IgnoreInput(true).Style(s.Width(s.Fill), s.Position(func() s.PositionMode {
					if a.view.mode.Get() == normalWindow {
						return s.Relative
					}
					return s.Absolute
				}), s.Bottom(0), s.ZIndex(1), s.Background(s.Palette.Surface)).Children(func() {
					ui.Show(func() bool { return a.hp && show.debug.Get() && a.diag.Get() != "" }, func() { ui.Text(a.diag).Style(s.FontSize(11), s.NoWrap(true), s.Ellipsis("…")) })
					ui.Show(func() bool { return a.hp && a.hpHint.Get() != "" }, func() { ui.Text(a.hpHint).Style(s.FontSize(12), s.TextColor(s.Palette.Danger)) })
					ui.Show(a.dragOver, func() { ui.Text(locales.FileDropHint(a.files.uploadDir)) })
				})
				ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
					// 焦点留在画面，不弹出本地输入法。
					a.img = ui.Image(a.bitmap).Fit(ui.Contain).Label(locales.RemoteScreen()).Style(s.Width(s.Fill), s.Height(s.Fill)).Focusable().AutoFocus()
					a.bindMouse(a.img, func() bool { return settings.ReverseScroll })
					a.bindKeyboard(a.img)
					a.bindClipboard()
					a.bindScale()
					a.bindFileDrop()
					a.cursorOverlay()
				})
				ui.Dialog(a.downloadOpen, func(panel ui.Element) { a.downloadDialog(c, panel) })
				ui.Dialog(a.fileTransferOpen, func(panel ui.Element) { a.fileTransferDialog(c, panel) })
			})
			if entry.showFiles {
				entry.showFiles = false
				a.fileTransferOpen.Set(true)
			}
		}

		// 每次拨号都使用独立的取消上下文和解码器，连接成功后才保存密码。
		runDial := func(entry *connectionEntry, p profiles.Profile, pw string, saveAfter bool) {
			var opts session.Options
			if entry.transfer {
				opts.NoFramebufferRequests = true
			} else {
				opts = session.Options{
					Adaptive:        p.Adaptive && !p.HighPerformance,
					HighPerformance: p.HighPerformance,
					HEVC:            p.HighPerformance && p.HEVC,
					VirtualDisplay:  p.Adaptive && p.VirtualDisplay && !p.HighPerformance,
				}
			}
			errText.Set("")
			ctx, cancel := context.WithCancel(dialCtx)
			entry.cancel = cancel
			go func() {
				result := &dialResult{}
				if opts.HighPerformance {
					result.decoder, result.err = newVideoDecoder(opts.HEVC)
				}
				if result.err == nil && ctx.Err() == nil {
					result.remote, result.err = dial(ctx, p.Host, p.EffectivePort(), p.User, pw, opts)
				}
				// 主界面退出后 Post 可能不再执行，取消回调接管尚未交付的结果。
				stopRelease := context.AfterFunc(ctx, result.close)
				c.Post(func() {
					if !stopRelease() {
						return
					}
					defer cancel()
					if ctx.Err() != nil || entries[p.ID] != entry {
						result.close()
						return
					}
					if result.err != nil {
						result.close()
						failed[p.ID] = true
						if entry.transfer {
							remove(p.ID)
							errText.Set(locales.ConnectionFailed(p.Title() + " · " + result.err.Error()))
						} else {
							entry.result.Set(&dialResult{err: result.err})
							notify()
						}
						return
					}
					if saveAfter {
						setSecret(p.ID, pw)
					}
					now := time.Now()
					update(p.ID, func(q *profiles.Profile) {
						q.LastUsed = now
						if saveAfter {
							q.SavePassword = true
						}
					})
					if entry.transfer {
						remove(p.ID)
						r := result.remote
						sender, ok := fileTransferSupported(r)
						if !ok {
							_ = r.Close()
							errText.Set(locales.FileCopyUnsupported())
							return
						}
						a := &homeFileTransfer{
							profile:       p,
							fileTransfers: newFileTransfers(c, r, sender, fileUploadTargetDir(p.User), true),
						}
						transfer.Set(a)
						go a.read(c, func(err error) {
							if transfer.Peek() == a {
								closeTransfer(a)
								errText.Set(locales.ConnectionLost(err.Error()))
							}
						})
						return
					}
					entry.result.Set(result)
					notify()
				})
			}()
		}

		dialProfile := func(p profiles.Profile, pw string, saveAfter bool) {
			entry := entries[p.ID]
			if !entry.transfer {
				entry.result = ui.NewSignal[*dialResult](nil)
				retryProfile := p
				retryProfile.SavePassword = p.SavePassword || saveAfter
				entry.window = open(sessionWindowOptions(p), func(w sessionWindow) {
					ui.DynamicOn(entry.result.Get, func(result *dialResult) {
						if entries[p.ID] != entry {
							return
						}
						switch {
						case result == nil:
							connectionStatus(p, nil, w.Close, nil)
						case result.err != nil:
							connectionStatus(retryProfile, result.err, w.Close, func(password string, save bool) {
								if entries[p.ID] != entry || entry.result.Peek() != result {
									return
								}
								retryProfile.SavePassword = save
								delete(failed, p.ID)
								entry.result.Set(nil)
								notify()
								runDial(entry, p, password, save)
							})
						default:
							start(result.remote, result.decoder, p, w, entry)
						}
					})
				}, func() {
					if entries[p.ID] == entry {
						if a := entry.session; a != nil && !a.closed {
							a.shoot() // 断开前再截一张，卡片保留最后的画面
						}
						remove(p.ID)
						entry.close()
					}
				})
			}
			runDial(entry, p, pw, saveAfter)
		}

		askPassword := func(p profiles.Profile, entry *connectionEntry, fromTray bool) {
			f := newAskForm(p)
			if !fromTray {
				prompts = append(prompts, f)
				nextPrompt()
				return
			}
			opts := mygo.WindowOptions{Title: locales.EnterPassword(), Width: passwordDialogWidth, Height: 192, UseContentSize: true}
			entry.window = open(opts, func(w sessionWindow) {
				panel := ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill))
				panel.Children(func() {
					askDialog(f, panel, func() {
						if f.submitted || entries[p.ID] != entry {
							return
						}
						f.submitted = true
						w.Close()
						dialProfile(p, f.pw.Peek(), f.save.Peek())
					}, w.Close)
				})
			}, func() {
				if !f.submitted && entries[p.ID] == entry {
					remove(p.ID)
				}
			})
		}

		// 在读取凭据前登记设备，保证每个配置只启动一次连接。
		connectProfile := func(id string, forTransfer, fromTray bool) {
			if e := entries[id]; e != nil {
				if fromTray && e.window == nil && (e.transfer || asking.Peek() != nil && asking.Peek().p.ID == id) {
					showHome()
				}
				e.activate(forTransfer)
				return
			}
			if a := transfer.Peek(); a != nil && (forTransfer || a.profile.ID == id) {
				if fromTray {
					showHome()
				}
				if a.profile.ID == id && forTransfer {
					a.fileTransferOpen.Set(true)
					errText.Set("")
				} else {
					errText.Set(locales.HomeTransferBusy())
				}
				return
			}
			if forTransfer {
				for _, e := range entries {
					if e.transfer {
						errText.Set(locales.HomeTransferBusy())
						return
					}
				}
			}
			p, ok := find(id)
			if !ok {
				return
			}
			entry := &connectionEntry{transfer: forTransfer}
			entries[id] = entry
			delete(failed, id)
			notify()
			errText.Set("")
			if !p.SavePassword {
				askPassword(p, entry, fromTray)
				return
			}
			go func() {
				pw, err := store.Password(id)
				c.Post(func() {
					if viewGone || entries[id] != entry {
						return
					}
					if err != nil || pw == "" {
						askPassword(p, entry, fromTray)
						return
					}
					dialProfile(p, pw, false)
				})
			}()
		}
		openEdit := func(id string) {
			if p, ok := find(id); ok {
				editing.Set(newEditForm(p, false))
			}
		}
		duplicate := func(id string) {
			p, ok := find(id)
			if !ok {
				return
			}
			p.ID, p.Name, p.SavePassword, p.LastUsed = profiles.NewID(), locales.DuplicateName(p.Title()), false, time.Time{}
			list.Set(append(slices.Clone(list.Peek()), p))
			persist()
		}
		saveEdit := func(f *editForm) {
			p, msg := f.validate()
			if msg != "" {
				f.err.Set(msg)
				return
			}
			pw := f.pw.Peek()
			if f.save.Peek() {
				p.SavePassword = f.orig.SavePassword
				if pw != "" {
					setSecret(p.ID, pw)
					p.SavePassword = true
				}
			} else {
				p.SavePassword = false
				if f.orig.SavePassword {
					delSecret(p.ID)
				}
			}
			next := slices.Clone(list.Peek())
			if f.isNew {
				next = append(next, p)
			} else if i := slices.IndexFunc(next, func(q profiles.Profile) bool { return q.ID == p.ID }); i >= 0 {
				next[i] = p
			} else {
				next = append(next, p)
			}
			list.Set(next)
			persist()
			if p.NoShotCover { // 关掉封面后内存和磁盘上的截图都不留
				delete(shots, p.ID)
				shotW.put(p.ID, nil)
				notify()
			}
			editing.Set(nil)
		}
		deleteProfile := func(id string) {
			next := slices.DeleteFunc(slices.Clone(list.Peek()), func(p profiles.Profile) bool { return p.ID == id })
			list.Set(next)
			if sel.Peek() == id {
				sel.Set("")
			}
			delSecret(id)
			delete(shots, id)
			shotW.put(id, nil)
			delete(failed, id)
			persist()
			deleting.Set("")
		}
		actions := cardActions{
			connect:   func(id string) { connectProfile(id, false, false) },
			transfer:  func(id string) { connectProfile(id, true, false) },
			edit:      openEdit,
			duplicate: duplicate,
			remove:    func(id string) { deleting.Set(id) },
			status: func(id string) cardStatus {
				changed.Get()
				e := entries[id]
				switch {
				case e.connected():
					return cardConnected
				case e != nil && (e.result == nil || e.result.Peek() == nil):
					return cardConnecting
				case e != nil || failed[id]:
					return cardError
				}
				return cardIdle
			},
			shot: func(id string) *ui.Bitmap { changed.Get(); return shots[id] },
		}

		if tray != nil {
			quickConnect := func(id string) { c.Post(func() { connectProfile(id, false, true) }) }
			trayQuit := func() {
				c.Post(func() {
					if hasConnections() {
						showHome()
						confirmQuit.Set(confirmDisconnect)
					} else {
						quit()
					}
				})
			}
			ui.Effect(func() { tray.SetMenu(trayMenu(locales.In(c.Locale()), list.Get(), showHome, quickConnect, trayQuit)) })
		}

		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Gap(8), s.Padding(16)).Children(func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Spacer()
				ui.Button(locales.Settings).OnClick(func() { settingsOpen.Set(true) })
				ui.Button("+").Label(locales.AddDevice()).OnClick(func() {
					editing.Set(newEditForm(profiles.Profile{ID: profiles.NewID()}, true))
				})
				ui.SearchField(query).Placeholder(locales.Search()).Label(locales.Search()).Style(s.Width(200))
			})
			ui.Text(locales.SavedDevices).Style(s.FontWeight(s.Bold))
			if loadErr != nil {
				ui.Text(locales.LoadConfigFailed(loadErr.Error())).Style(s.TextColor(s.Palette.Danger))
			}
			ui.Show(func() bool { return errText.Get() != "" }, func() {
				ui.Text(errText).Style(s.TextColor(s.Palette.Danger))
			})
			ui.Show(func() bool { return len(list.Get()) == 0 }, func() {
				ui.Text(locales.NoDevices)
			}, func() {
				ui.GridView(shown, func(p profiles.Profile) string { return p.ID }, func(p profiles.Profile, r ui.ListRow) {
					deviceCard(p, r, actions)
				}).CellSize(200, 120).Select(sel).OnActivate(func(p profiles.Profile) { actions.connect(p.ID) }).
					ItemLabel(func(p profiles.Profile) string { return p.Title() }).
					Label(locales.SavedDevices()).Style(s.Grow(1), s.Gap(12))
			})

			ui.DialogFor(editing, func(f *editForm, panel ui.Element) {
				editDialog(f, panel, func() { saveEdit(f) }, func() { editing.Set(nil) })
			})
			ui.DialogFor(asking, func(f *askForm, panel ui.Element) {
				panel.Style(s.Width(passwordDialogWidth), s.MaxWidth(s.Percent(100)))
				askDialog(f, panel, func() {
					f.submitted = true
					asking.Set(nil)
					dialProfile(f.p, f.pw.Peek(), f.save.Peek())
				}, func() { asking.Set(nil) })
			})
			ui.DialogFor(confirmQuit, func(prompt closePrompt, panel ui.Element) {
				panel.Style(s.Width(420), s.Gap(8))
				ui.Text(locales.CloseMainWindow)
				ui.Show(func() bool { return sessionCount() > 0 }, func() {
					ui.Text(func() string { return locales.ConfirmQuitSessions(sessionCount()) })
				})
				ui.Show(func() bool { return transfer.Get() != nil }, func() { ui.Text(locales.QuitStopsTransfer) })
				remember := ui.NewSignal(false)
				if prompt == chooseHideOrQuit {
					ui.Checkbox(remember, locales.RememberChoice())
				}
				ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
					if prompt == chooseHideOrQuit {
						ui.Button(locales.MinimizeToTray).OnClick(func() {
							if remember.Peek() {
								setCloseAction(profiles.CloseActionTray)
							}
							confirmQuit.Set(noClosePrompt)
							main.Hide()
						})
					}
					ui.Button(locales.Cancel).OnClick(func() { confirmQuit.Set(noClosePrompt) })
					ui.PrimaryButton(func() string {
						if hasConnections() {
							return locales.DisconnectAndQuit()
						}
						return locales.QuitApp()
					}).OnClick(func() {
						if remember.Peek() {
							setCloseAction(profiles.CloseActionQuit)
						}
						quit()
					})
				})
			})
			ui.Dialog(settingsOpen, func(panel ui.Element) {
				settingsDialog(panel, settings.CloseAction, setCloseAction, func() { settingsOpen.Set(false) })
			})
			ui.DialogFor(deleting, func(id string, panel ui.Element) {
				p, _ := find(id)
				panel.Label(locales.DeleteDevice()).Style(s.Width(340), s.Gap(8))
				ui.Text(locales.DeleteDeviceConfirm(p.Title()))
				ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
					ui.Button(locales.Cancel()).OnClick(func() { deleting.Set("") })
					ui.PrimaryButton(locales.Delete()).OnClick(func() { deleteProfile(id) })
				})
			})
			ui.Dynamic(func() {
				if a := transfer.Get(); a != nil {
					ui.Dialog(a.fileTransferOpen, func(panel ui.Element) { a.dialog(c, panel) })
				}
			})
		})

	}
}

// bindMouse 把图像元素上的鼠标事件换算成帧缓冲坐标，交给发送队列。
// 事件处理器都在主线程，只入队，不做网络 IO。元素尺寸和帧尺寸每次现取。
func (a *activeSession) bindMouse(img ui.Element, reverseScroll func() bool) {
	// convert 把元素框内的点换算成帧缓冲坐标；还没有帧或会话已关闭时 ok 为假。
	convert := func(x, y float32) (px, py int, inside, ok bool) {
		fb := a.fbSize.Peek()
		if a.closed || fb.X == 0 || fb.Y == 0 {
			return 0, 0, false, false
		}
		// 高性能会话以 Mac 确认的布局为坐标系：降分辨率过渡期间解码出的帧可能还是旧尺寸。
		// 1x 下布局像素等于点；2x 时指针坐标按像素还是点，需要再确认。
		if a.hp && a.layoutPx.X > 0 && a.layoutPx.Y > 0 {
			fb = a.layoutPx
		}
		b := img.LayoutBounds()
		px, py, inside = input.Contain(x, y, b.W, b.H, fb.X, fb.Y)
		return px, py, inside, true
	}
	img.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress, ui.PointerMove, ui.PointerRelease:
			a.pointer.Set(ui.Point{X: ev.X, Y: ev.Y})
		}
		px, py, inside, ok := convert(ev.X, ev.Y)
		if !ok {
			return
		}
		switch ev.Kind {
		case ui.PointerPress:
			bit := buttonBit(ev.Button)
			if bit == 0 || !inside {
				return
			}
			a.queue.Pointer(a.mask, px, py) // 先移动到位置，再按下
			a.mask |= bit
			a.queue.Pointer(a.mask, px, py)
		case ui.PointerMove:
			// 拖出画面边缘时坐标被夹住，Mac 上的拖拽停在边上。
			if a.mask != 0 {
				a.queue.Pointer(a.mask, px, py)
			}
		case ui.PointerRelease:
			bit := buttonBit(ev.Button)
			if bit == 0 || a.mask&bit == 0 {
				return
			}
			a.mask &^= bit
			a.queue.Pointer(a.mask, px, py)
		case ui.PointerCancel:
			// 防止按键卡住。
			if a.mask != 0 {
				a.mask = 0
				a.queue.Pointer(0, px, py)
			}
		}
	})
	img.OnPointerMove(func(x, y float32) {
		a.view.atEdge(a.mask == 0 && y >= 0 && y < 4)
		a.pointer.Set(ui.Point{X: x, Y: y})
		if px, py, inside, ok := convert(x, y); ok && inside {
			a.queue.Pointer(a.mask, px, py)
		}
	})
	img.OnHover(func(over bool) {
		if !over {
			a.view.atEdge(false)
			a.pointer.Set(ui.Point{X: -1, Y: -1})
		}
	})
	img.OnScroll(func(ev ui.ScrollEvent) bool {
		px, py, _, ok := convert(ev.X, ev.Y)
		if !ok || !a.remote.ServerInit().Accepts(0x17) {
			return true
		}
		// DIP 当作点数；小数部分留到下次。
		if reverseScroll() {
			ev.DX, ev.DY = -ev.DX, -ev.DY
		}
		a.scrollX += ev.DX
		a.scrollY += ev.DY
		dx, dy := int(a.scrollX), int(a.scrollY)
		a.scrollX -= float32(dx)
		a.scrollY -= float32(dy)
		if dx != 0 || dy != 0 {
			a.queue.Scroll(dx, dy, px, py)
		}
		return true
	})
}

// buttonBit 把 mygo 的按键编号换成 Apple 掩码位，不认识的返回 0。
func buttonBit(button int) uint8 {
	switch button {
	case 0:
		return session.ButtonLeft
	case 1:
		return session.ButtonRight
	case 2:
		return session.ButtonMiddle
	}
	return 0
}

// presetButton 是顶栏的修饰键预设切换按钮；切换后用 onChange 通知调用方（toPC 表示切到"Mac 键位"）。
func (a *activeSession) presetButton(onChange func(toPC bool)) {
	ui.Button(func() string {
		if a.preset.Get() == input.PresetPC {
			return locales.MacKeys()
		}
		return "Ctrl→⌘"
	}).OnClick(func() {
		// 先按旧预设放开按住的键，避免卡住旧映射的修饰键。
		a.releaseAll()
		if a.preset.Peek() == input.PresetMac {
			a.preset.Set(input.PresetPC)
			onChange(true)
		} else {
			a.preset.Set(input.PresetMac)
			onChange(false)
		}
		a.img.Focus()
	})
}

// bindKeyboard 把画面元素上的按键按物理位置（HID usage）发给 Mac。
// 处理器都在主线程，只入队，不做网络 IO；没有帧时不发送。
func (a *activeSession) bindKeyboard(img ui.Element) {
	img.OnKey(func(ev ui.KeyEvent) bool {
		usage := uint16(ev.Code)
		keysym, ok := input.KeysymShift(usage, a.preset.Peek(), a.shiftHeld())
		if !ok {
			return false
		}
		// 已知的键一律拿走，Tab、方向键、Alt 不再被 mygo 用来移动焦点或打开菜单。
		if a.closed || a.fbSize.Peek().X == 0 {
			return true
		}
		if old, held := a.keys[usage]; held {
			// 漏了抬起，或系统自动重复（Mac 不会自己重复按住的键）：先抬起再按下。
			a.queue.Key(old, false)
		}
		a.queue.Key(keysym, true)
		a.keys[usage] = keysym
		return true
	})
	img.OnKeyUp(func(ev ui.KeyEvent) bool {
		usage := uint16(ev.Code)
		keysym, held := a.keys[usage]
		if !held {
			return false
		}
		delete(a.keys, usage)
		a.queue.Key(keysym, false)
		return true
	})
	// 焦点离开画面（含窗口失去键盘，此时焦点元素失焦）后，平台的抬起事件可能收不到，主动释放。
	img.OnFocus(func(on bool) {
		if !on {
			a.releaseAll()
		}
	})
	// 窗口不再是激活窗口时同样释放。
	active := ui.Current().WindowActive()
	ui.Effect(func() {
		if !active.Get() {
			a.releaseAll()
		}
	})
}

// releaseAll 对已按下的键各发一次抬起（先非修饰键，再修饰键）并清空表。
func (a *activeSession) releaseAll() {
	if len(a.keys) == 0 {
		return
	}
	usages := make([]uint16, 0, len(a.keys))
	for u := range a.keys {
		usages = append(usages, u)
	}
	slices.SortFunc(usages, func(x, y uint16) int {
		if mx, my := input.IsModifier(x), input.IsModifier(y); mx != my {
			if mx {
				return 1
			}
			return -1
		}
		return int(x) - int(y)
	})
	for _, u := range usages {
		a.queue.Key(a.keys[u], false)
	}
	clear(a.keys)
}

// runAudio 解码并播放音频单元，直到 channel 关闭。解码器或播放器打不开时不影响会话：
// 记下错误，继续排空 channel（发送端不会阻塞）。丢包只计数，不做插值。
func runAudio(units <-chan hpstream.AudioUnit, diag *hpDiag) {
	drain := func() {
		for range units {
		}
	}
	dec, err := newAudioDecoder()
	if err != nil {
		diag.setAudioErr(err)
		drain()
		return
	}
	player, err := openAudio()
	if err != nil {
		diag.setAudioErr(err)
		dec.Close()
		drain()
		return
	}
	defer func() {
		if dec != nil {
			dec.Close()
		}
		_ = player.Close()
	}()
	var (
		pcm      []int16
		haveLast bool
		lastSSRC uint32
		lastSeq  uint16
	)
	for u := range units {
		switch {
		case !haveLast || u.SSRC != lastSSRC:
			if haveLast {
				// 新的流，旧解码器状态无效。
				if dec != nil {
					dec.Close()
					dec = nil
				}
				if d, err := newAudioDecoder(); err != nil {
					diag.setAudioErr(err)
				} else {
					dec = d
				}
			}
		case u.Seq != lastSeq+1:
			if gap := u.Seq - lastSeq - 1; gap < 0x8000 { // 更大的差值是乱序或重复，不算丢包
				diag.audioLost.Add(uint64(gap))
			}
		}
		haveLast, lastSSRC, lastSeq = true, u.SSRC, u.Seq
		if dec == nil {
			continue
		}
		out, err := dec.Decode(u.Data, pcm[:0])
		pcm = out
		if err != nil {
			diag.audioErrs.Add(1)
			diag.setAudioErr(err)
			continue
		}
		if len(out) == 0 {
			continue
		}
		diag.audioFrames.Add(1)
		player.Write(out)
		diag.audioBufMs.Store(uint64(player.Buffered() / time.Millisecond))
	}
}
