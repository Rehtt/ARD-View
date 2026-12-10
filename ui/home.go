package ui

import (
	"context"
	"fmt"
	"image"
	"slices"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/rehtt/ard/internal/frames"
	"github.com/rehtt/ard/internal/input"
	"github.com/rehtt/ard/internal/remote"
	"github.com/rehtt/ard/internal/session"
)

// Remote 是会话视图读取更新、发送输入和查询 RTT 的接口。
type Remote interface {
	ReadUpdate() (session.Update, error)
	Framebuffer() *image.RGBA
	ServerInit() session.ServerInit
	RTT() (time.Duration, bool)
	SendPointer(mask uint8, x, y int) error
	SendScroll(dx, dy, x, y int) error
	SendKey(keysym uint32, down bool) error
	Close() error
}

// Dialer 建立连接并完成认证。ctx 取消时应尽快返回。
type Dialer func(ctx context.Context, host string, port int, user, password string) (Remote, error)

func dialReal(ctx context.Context, host string, port int, user, password string) (Remote, error) {
	c, err := remote.Dial(ctx, host, port, user, password)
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

	stats       *ui.Signal[string]
	frameCount  int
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
	keys map[uint16]uint32
	img  ui.Element // 画面元素，切换预设后把焦点还给它
}

func (a *activeSession) close() {
	if !a.closed {
		a.closed = true
		a.cancelStats()
		// 会话关闭时只清表、不补发抬起：队列随即关闭，连接也要断了，
		// Mac 会在会话结束时自己释放按键。
		clear(a.keys)
		a.queue.Close()
		_ = a.remote.Close()
	}
}

func (a *activeSession) startStats(c *ui.Context) {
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
		a.stats.Set(fmt.Sprintf(" · %d 帧/秒 · 延迟 %s", a.frameCount, latency))
		a.frameCount = 0
		a.cancelStats = c.After(time.Second, tick)
	}
	a.cancelStats = c.After(time.Second, tick)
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

		dialCtx, cancelDial := context.WithCancel(context.Background())
		viewGone := false
		ui.OnCleanup(func() {
			viewGone = true
			cancelDial()
			if a := current.Peek(); a != nil {
				a.close()
			}
		})

		start := func(r Remote) {
			a := &activeSession{
				remote:      r,
				stats:       ui.NewSignal(""),
				bitmap:      ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1))),
				queue:       input.NewQueue(r),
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
					a.bitmap.Update(f)
					a.frameCount++
					a.fbSize.Set(f.Rect.Size())
					a.info.Set(fmt.Sprintf("%s %d×%d", a.name, f.Rect.Dx(), f.Rect.Dy()))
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
					if len(u.Cursors) > 0 || u.Layout != nil {
						c.Post(func() { a.updateCursor(u.Cursors, u.Layout) })
					}
					if len(u.Rects) > 0 || u.Resized {
						if ex.Publish(r.Framebuffer()) {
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
			errText.Set("")
			connecting.Set(true)
			go func() {
				r, err := dial(dialCtx, h, p, u, pw)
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
							return a.info.Get() + a.stats.Get()
						}
						return ""
					})
					ui.Spacer()
					if a := current.Peek(); a != nil {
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
