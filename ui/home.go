package ui

import (
	"context"
	"fmt"
	"image"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/rehtt/ard/internal/frames"
	"github.com/rehtt/ard/internal/input"
	"github.com/rehtt/ard/internal/remote"
	"github.com/rehtt/ard/internal/session"
	"github.com/rehtt/ard/internal/winhook"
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
	FetchPasteboard() error
	SendPasteboardText(text string) error
	Close() error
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
func Home() { App(dialReal)() }

// activeSession 是一次已建立的会话，只在主线程上访问。
type activeSession struct {
	remote Remote
	bitmap *ui.Bitmap
	info   *ui.Signal[string] // 顶栏文字：名字和分辨率
	name   string
	closed bool

	stats       *ui.Signal[statsText]
	frameCount  int
	lastBytes   uint64 // 上一次统计时的累计字节数
	cancelStats func()

	queue   *input.Queue            // 鼠标事件发送队列，由独立 goroutine 发送
	mask    uint8                   // 当前按下的鼠标键（Apple 掩码）
	fbSize  *ui.Signal[image.Point] // 最近一次拿到的帧尺寸，零值表示还没有帧
	scrollX float32                 // 滚轮的小数余数（点）
	scrollY float32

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

	lastClip string                // 上次同步的剪贴板文本（已归一化换行），只在主线程读写
	clip     *latestSender[string] // 剪贴板发送 goroutine 的待发槽

	scaler    *latestSender[float64] // 缩放请求发送 goroutine 的待发槽
	scaleSel  ui.Reader[int]         // 缩放选择，属于 App
	effScale  float64                // Mac 报告的生效缩放系数，没收到过布局时为 1
	lastReq   float64                // 上一次请求的系数，初始 1 表示不发请求
	cancelFit func()                 // 适应窗口的防抖定时器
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
		c.mu.Lock()
		p := c.pending
		c.pending = nil
		c.mu.Unlock()
		if p != nil {
			_ = send(*p)
		}
	}
}

// normClip 把 CRLF 换成 LF，仅用于比较。
func normClip(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }

// pushLocal 读本地剪贴板，与上次同步的文本不同就交给发送 goroutine。
func (a *activeSession) pushLocal(c *ui.Context) {
	if a.closed {
		return
	}
	text := c.Clipboard().Text()
	if text == "" {
		return
	}
	if n := normClip(text); n != a.lastClip {
		a.lastClip = n
		a.clip.put(text)
	}
}

// pullRemote 把 Mac 发来的文本写入本地剪贴板，与上次同步的文本相同或为空则跳过。
func (a *activeSession) pullRemote(c *ui.Context, text string) {
	if a.closed || text == "" {
		return
	}
	if n := normClip(text); n != a.lastClip {
		a.lastClip = n
		c.Clipboard().SetText(text)
	}
}

// bindClipboard 在会话开始和窗口重新激活时把本地剪贴板推给 Mac。
// 窗口不在前台时不推送，避免把用户在别处复制的内容（如密码）发给 Mac。
func (a *activeSession) bindClipboard() {
	c := ui.Current()
	active := c.WindowActive()
	ui.Effect(func() {
		if active.Get() {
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
	keysym, ok := input.Keysym(usage, a.preset.Peek())
	if !ok {
		return
	}
	if old, held := a.keys[usage]; held {
		a.queue.Key(old, false)
	}
	a.queue.Key(keysym, true)
	a.keys[usage] = keysym
}

// ready 报告会话能不能接收被拦截的按键：未关闭、窗口激活、画面有焦点、已有帧。
func (a *activeSession) ready(active ui.Reader[bool]) bool {
	return !a.closed && active.Peek() && a.img.Focused() && a.fbSize.Peek().X != 0
}

func (a *activeSession) close() {
	if !a.closed {
		a.closed = true
		a.cancelStats()
		if a.cancelFit != nil {
			a.cancelFit()
			a.cancelFit = nil
		}
		// 会话关闭时只清表、不补发抬起：队列随即关闭，连接也要断了，
		// Mac 会在会话结束时自己释放按键。
		clear(a.keys)
		a.queue.Close()
		close(a.clip.done)
		close(a.scaler.done)
		_ = a.remote.Close()
	}
}

// statsText 是最近一次统计的三项文字，空串表示还没有统计值。
type statsText struct{ fps, latency, speed string }

// showStats 是顶栏统计项的显示开关，属于 App，断开重连后保持。
type showStats struct{ fps, latency, speed *ui.Signal[bool] }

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
	return b.String()
}

func formatSpeed(n uint64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("网速 %d B/s", n)
	case n < 1024*1024:
		return fmt.Sprintf("网速 %.1f KB/s", float64(n)/1024)
	}
	return fmt.Sprintf("网速 %.1f MB/s", float64(n)/(1024*1024))
}

func (a *activeSession) startStats(c *ui.Context) {
	a.lastBytes, _ = a.remote.BytesRead()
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
		speed := "网速 --"
		if n, ok := a.remote.BytesRead(); ok {
			speed = formatSpeed(n - a.lastBytes)
			a.lastBytes = n
		}
		a.stats.Set(statsText{
			fps:     fmt.Sprintf("%d 帧/秒", a.frameCount),
			latency: "延迟 " + latency,
			speed:   speed,
		})
		a.frameCount = 0
		a.cancelStats = c.After(time.Second, tick)
	}
	a.cancelStats = c.After(time.Second, tick)
}

// statsMenuButton 是顶栏的统计项显示菜单。
func (a *activeSession) statsMenuButton(show showStats) {
	ui.MenuButton("状态", func(m *ui.Menu) {
		toggle := func(name string, sig *ui.Signal[bool]) {
			m.Item(name).Checked(sig.Peek()).OnClick(func() {
				sig.Set(!sig.Peek())
				a.img.Focus()
			})
		}
		toggle("帧率", show.fps)
		toggle("延迟", show.latency)
		toggle("网速", show.speed)
	})
}

// systemKeysMenuButton 是顶栏的系统键转发开关，默认关闭。
func (a *activeSession) systemKeysMenuButton(on *ui.Signal[bool], set func(bool)) {
	ui.MenuButton("系统键", func(m *ui.Menu) {
		m.Item("转发 Win、Alt+Tab 等").Checked(on.Peek()).OnClick(func() {
			set(!on.Peek())
			a.img.Focus()
		})
	})
}

// 缩放选项：前三项是固定系数，最后一项按窗口大小计算。
var scaleChoices = []struct {
	label  string
	factor float64
}{{"100%", 1}, {"75%", 0.75}, {"50%", 0.5}, {"适应窗口", 0}}

const scaleFit = 3

// scaleMenuButton 是顶栏的缩放选择菜单，当前选中的项打勾。
func (a *activeSession) scaleMenuButton(sel *ui.Signal[int]) {
	ui.MenuButton("缩放", func(m *ui.Menu) {
		for i, ch := range scaleChoices {
			m.Item(ch.label).Checked(sel.Peek() == i).OnClick(func() {
				sel.Set(i)
				a.applyScale()
				a.img.Focus()
			})
		}
	})
}

// requestScale 请求系数 f，与上一次请求相同则不发。只在主线程调用。
func (a *activeSession) requestScale(f float64) {
	if a.closed || f == a.lastReq {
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
	if windowDPIScale != nil {
		if d := windowDPIScale(); d > 0 {
			dpi = d
		}
	}
	w, h := math.Round(float64(fb.X)/eff), math.Round(float64(fb.Y)/eff)
	f := min(1, float64(box.Width)*dpi/w, float64(box.Height)*dpi/h)
	f = math.Round(min(1, max(0.1, f))*100) / 100
	a.requestScale(f)
}

// bindScale 监听画面元素尺寸，选择适应窗口时防抖 500 ms 后重新计算。
func (a *activeSession) bindScale() {
	c := ui.Current()
	a.boxSize = a.img.Size()
	ui.Effect(func() {
		size := a.boxSize.Get()
		if a.closed || size.Width <= 0 || a.scaleSel.Peek() != scaleFit {
			return
		}
		if a.cancelFit != nil {
			a.cancelFit()
		}
		a.cancelFit = c.After(500*time.Millisecond, a.fitNow)
	})
}

// App 返回使用 dial 建立连接的根视图。
func App(dial Dialer) func() {
	return func() {
		c := ui.Current()
		host := ui.NewSignal("")
		port := ui.NewSignal("5900")
		user := ui.NewSignal("")
		password := ui.NewSignal("")
		errText := ui.NewSignal("")
		connecting := ui.NewSignal(false)
		current := ui.NewSignal[*activeSession](nil)
		show := showStats{ui.NewSignal(true), ui.NewSignal(true), ui.NewSignal(true)}
		scaleSel := ui.NewSignal(0)       // 缩放选择（scaleChoices 下标），属于 App，断开重连后保持
		quality := ui.NewSignal(0)        // 画质：0 无损，1 Adaptive，属于 App，断开重连后保持
		systemKeys := ui.NewSignal(false) // 转发系统键开关，属于 App，断开重连后保持
		var filter winhook.Filter
		var uninstallHook func()

		dialCtx, cancelDial := context.WithCancel(context.Background())
		viewGone := false
		active := c.WindowActive()
		// onSystemKey 是低级钩子的回调，由 Windows 在安装钩子的主线程上同步调用，
		// 所以可以直接读写 a.keys 和 a.queue。不满足条件时立刻放行，不调用 filter.Handle。
		onSystemKey := func(ev winhook.Event) (uint16, bool) {
			a := current.Peek()
			if !systemKeys.Peek() || a == nil || !a.ready(active) || !ourWindowForeground() {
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
		ui.OnCleanup(func() {
			viewGone = true
			if uninstallHook != nil {
				uninstallHook()
				uninstallHook = nil
			}
			cancelDial()
			if a := current.Peek(); a != nil {
				a.close()
			}
		})

		start := func(r Remote) {
			a := &activeSession{
				remote:      r,
				stats:       ui.NewSignal(statsText{}),
				bitmap:      ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1))),
				queue:       input.NewQueue(r),
				clip:        newLatestSender[string](),
				scaler:      newLatestSender[float64](),
				scaleSel:    scaleSel,
				effScale:    1,
				lastReq:     1,
				preset:      ui.NewSignal(input.PresetMac),
				keys:        map[uint16]uint32{},
				fbSize:      ui.NewSignal(image.Point{}),
				cursorCache: make(map[uint32]*cursorShape),
				cursor:      ui.NewSignal[*cursorShape](nil),
				ratio:       ui.NewSignal(float32(1)),
				pointer:     ui.NewSignal(ui.Point{X: -1, Y: -1}),
			}
			go func() {
				// 发送出错说明连接已不可用：关闭 Remote，读 goroutine 随之出错并走断开路径。
				if err := a.queue.Run(); err != nil {
					_ = r.Close()
				}
			}()
			go a.clip.run(r.SendPasteboardText)
			go a.scaler.run(r.SetServerScaling)
			init := r.ServerInit()
			a.name = init.Name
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
					a.frameCount++
					a.fbSize.Set(f.Rect.Size())
					a.info.Set(fmt.Sprintf("%s %d×%d", a.name, f.Rect.Dx(), f.Rect.Dy()))
					if first {
						a.applyScale()
					}
				}
			}
			go func() {
				for {
					u, err := r.ReadUpdate()
					if err != nil {
						c.Post(func() {
							if a.closed {
								return
							}
							a.close()
							current.Set(nil)
							errText.Set("连接已断开：" + err.Error())
						})
						return
					}
					if slices.Contains(u.MiscStatus, 2) {
						// Mac 剪贴板变化，请求内容；Mac 不接受时出错，忽略。
						_ = r.FetchPasteboard()
					}
					if u.Pasteboard != nil && !u.PasteboardTooLarge {
						text := *u.Pasteboard
						c.Post(func() { a.pullRemote(c, text) })
					}
					if len(u.Cursors) > 0 || u.Layout != nil {
						c.Post(func() { a.updateCursor(u.Cursors, u.Layout) })
					}
					if len(u.Rects) > 0 || u.Resized {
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
			current.Set(a)
		}

		connect := func() {
			if connecting.Peek() {
				return
			}
			h := strings.TrimSpace(host.Peek())
			u := strings.TrimSpace(user.Peek())
			p, perr := strconv.Atoi(strings.TrimSpace(port.Peek()))
			switch {
			case h == "":
				errText.Set("连接失败：主机不能为空")
				return
			case perr != nil || p < 1 || p > 65535:
				errText.Set("连接失败：端口必须是 1 到 65535 的整数")
				return
			case u == "":
				errText.Set("连接失败：用户名不能为空")
				return
			}
			pw := password.Peek()
			opts := session.Options{Adaptive: quality.Peek() == 1}
			errText.Set("")
			connecting.Set(true)
			go func() {
				r, err := dial(dialCtx, h, p, u, pw, opts)
				c.Post(func() {
					if viewGone {
						if err == nil {
							_ = r.Close()
						}
						return
					}
					connecting.Set(false)
					if err != nil {
						errText.Set("连接失败：" + err.Error())
						return
					}
					start(r)
				})
			}()
		}

		disconnect := func() {
			if a := current.Peek(); a != nil {
				a.close()
				current.Set(nil)
				errText.Set("")
			}
		}

		ui.Show(func() bool { return current.Get() != nil }, func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Row().Style(s.Gap(8), s.Padding(s.Pad(6, 8))).Children(func() {
					ui.Text(func() string {
						if a := current.Get(); a != nil {
							return headerText(a.info.Get(), a.stats.Get(), show)
						}
						return ""
					}).Style(s.NoWrap(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0)) // 窗口窄时截断顶栏文字，按钮不被挤出
					ui.Spacer()
					if a := current.Peek(); a != nil {
						a.scaleMenuButton(scaleSel)
						a.statsMenuButton(show)
						a.systemKeysMenuButton(systemKeys, setSystemKeys)
						a.presetButton()
					}
					ui.Button("断开").OnClick(disconnect)
				})
				ui.Dynamic(func() {
					a := current.Peek()
					if a == nil {
						return
					}
					ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
						// 焦点留在画面，不弹出本地输入法。
						a.img = ui.Image(a.bitmap).Fit(ui.Contain).Label("远程画面").Style(s.Width(s.Fill), s.Height(s.Fill)).Focusable().AutoFocus()
						a.bindMouse(a.img)
						a.bindKeyboard(a.img)
						a.bindClipboard()
						a.bindScale()
						a.cursorOverlay()
					})
				})
			})
		}, func() {
			ui.Column().Style(s.Gap(8), s.Padding(16)).Children(func() {
				ui.TextInput(host).Placeholder("主机").Label("主机")
				ui.TextInput(port).Placeholder("端口").Label("端口")
				ui.TextInput(user).Placeholder("用户名").Label("用户名")
				ui.TextInput(password).Password(true).Placeholder("密码").Label("密码")
				ui.Segmented(quality, "无损", "Adaptive").Label("画质")
				ui.Button(func() string {
					if connecting.Get() {
						return "连接中…"
					}
					return "连接"
				}).Disabled(connecting.Get).OnClick(connect)
				ui.Show(func() bool { return errText.Get() != "" }, func() {
					ui.Text(errText).Style(s.TextColor(s.Palette.Danger))
				})
			})
		})
	}
}

// bindMouse 把图像元素上的鼠标事件换算成帧缓冲坐标，交给发送队列。
// 事件处理器都在主线程，只入队，不做网络 IO。元素尺寸和帧尺寸每次现取。
func (a *activeSession) bindMouse(img ui.Element) {
	// convert 把元素框内的点换算成帧缓冲坐标；还没有帧或会话已关闭时 ok 为假。
	convert := func(x, y float32) (px, py int, inside, ok bool) {
		fb := a.fbSize.Peek()
		if a.closed || fb.X == 0 || fb.Y == 0 {
			return 0, 0, false, false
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
		a.pointer.Set(ui.Point{X: x, Y: y})
		if px, py, inside, ok := convert(x, y); ok && inside {
			a.queue.Pointer(a.mask, px, py)
		}
	})
	img.OnHover(func(over bool) {
		if !over {
			a.pointer.Set(ui.Point{X: -1, Y: -1})
		}
	})
	img.OnScroll(func(ev ui.ScrollEvent) bool {
		px, py, _, ok := convert(ev.X, ev.Y)
		if !ok || !a.remote.ServerInit().Accepts(0x17) {
			return true
		}
		// DIP 当作点数；小数部分留到下次。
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

// presetButton 是顶栏的修饰键预设切换按钮。
func (a *activeSession) presetButton() {
	ui.Button(func() string {
		if a.preset.Get() == input.PresetPC {
			return "Mac 键位"
		}
		return "Ctrl→⌘"
	}).OnClick(func() {
		// 先按旧预设放开按住的键，避免卡住旧映射的修饰键。
		a.releaseAll()
		if a.preset.Peek() == input.PresetMac {
			a.preset.Set(input.PresetPC)
		} else {
			a.preset.Set(input.PresetMac)
		}
		a.img.Focus()
	})
}

// bindKeyboard 把画面元素上的按键按物理位置（HID usage）发给 Mac。
// 处理器都在主线程，只入队，不做网络 IO；没有帧时不发送。
func (a *activeSession) bindKeyboard(img ui.Element) {
	img.OnKey(func(ev ui.KeyEvent) bool {
		usage := uint16(ev.Code)
		keysym, ok := input.Keysym(usage, a.preset.Peek())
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
