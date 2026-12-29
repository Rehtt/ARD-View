package ui

import (
	"image"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Rehtt/ard-view/internal/profiles"
	"github.com/Rehtt/ard-view/ui/locales"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 设备卡片的渐变背景，作为包变量只建一次。
var cardGradient = ui.LinearGradient{Angle: 135, Oklab: true, Stops: []ui.GradientStop{
	{Color: s.Hex("#5b5fc7"), At: 0},
	{Color: s.Hex("#8b3a8f"), At: 0.5},
	{Color: s.Hex("#c2185b"), At: 1},
}}

// cardStatus 是设备卡片左上角显示的连接状态。
type cardStatus int

const (
	cardIdle       cardStatus = iota // 未连接
	cardConnecting                   // 正在连接
	cardConnected                    // 已连接
	cardError                        // 上一次连接失败或意外断开
)

func (st cardStatus) text() string {
	switch st {
	case cardConnecting:
		return locales.Connecting()
	case cardConnected:
		return locales.InSession()
	case cardError:
		return locales.StatusError()
	}
	return locales.StatusIdle()
}

// color 是状态小点的颜色：灰色未连接（含正在连接），绿色已连接，红色错误。
func (st cardStatus) color() s.Color {
	switch st {
	case cardConnected:
		return s.Hex("#22c55e")
	case cardError:
		return s.Hex("#ef4444")
	}
	return s.Hex("#9ca3af")
}

// folderIcon 是卡片右上角传输文件按钮的图标。
var folderIcon = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M3 6.5A1.5 1.5 0 0 1 4.5 5h4.4a1.5 1.5 0 0 1 1.2.6L11.5 7.5h8A1.5 1.5 0 0 1 21 9v8.5a1.5 1.5 0 0 1-1.5 1.5h-15A1.5 1.5 0 0 1 3 17.5z"/></svg>`))

// cardActions 是卡片和它的右键菜单触发的操作，参数是设备 ID。
type cardActions struct {
	connect, edit, duplicate, remove func(id string)
	transfer                         func(id string)
	status                           func(id string) cardStatus
	shot                             func(id string) *ui.Bitmap // 会话的最新截图，没有时为 nil
}

// matchProfile 判断 p 的 Title、Host、User 是否包含 q（q 已转小写）。
func matchProfile(p profiles.Profile, q string) bool {
	for _, v := range []string{p.Title(), p.Host, p.User} {
		if strings.Contains(strings.ToLower(v), q) {
			return true
		}
	}
	return false
}

// deviceCard 构建网格里一张设备卡片。卡片的无障碍名称由 GridView 的 ItemLabel 给出（Title）。
// 会话有截图后背景换成截图，指针移入时截图压暗一半。名称一直显示，地址只在指针移入时显示。
func deviceCard(p profiles.Profile, r ui.ListRow, act cardActions) {
	// 第二行是地址；没有起名时标题已经是地址，改为显示用户名。
	secondLine := p.Host
	if p.Name == "" {
		secondLine = locales.NoCredentials()
		if p.SavePassword {
			secondLine = p.User
		}
	}
	hasShot := func() bool { return act.shot(p.ID) != nil }
	pill := s.Of(s.Background(s.RGBA(0, 0, 0, 0.45)), s.Radius(999))
	fade := ui.Animate(&ui.Transition{Opacity: true, Animation: ui.Animation{Duration: 320 * time.Millisecond}})
	cover := s.Of(s.Position(s.Absolute), s.Top(0), s.Right(0), s.Bottom(0), s.Left(0))
	r.Element().Group().Style(
		ui.GradientFill(cardGradient), s.Radius(12), s.Padding(8), s.Overflow(s.Clip),
		s.Align(s.Stretch), s.Justify(s.SpaceBetween), s.TextColor(s.RGB(255, 255, 255)),
	).ContextMenu(func(m *ui.Menu) {
		m.Item(locales.Connect()).OnClick(func() { act.connect(p.ID) })
		m.Separator()
		m.Item(locales.Configure()).OnClick(func() { act.edit(p.ID) })
		m.Item(locales.Duplicate()).OnClick(func() { act.duplicate(p.ID) })
		m.Item(locales.DeleteEllipsis()).OnClick(func() { act.remove(p.ID) })
	})
	ui.Show(hasShot, func() {
		ui.Image(func() ui.ImageSource {
			if b := act.shot(p.ID); b != nil {
				return b
			}
			return blankShot // 截图清掉后、Show 卸载前可能再读一次
		}).Fit(ui.Cover).Label(locales.RemoteScreen()).IgnoreInput(true).Style(cover)
		ui.Box().IgnoreInput(true).Style(cover, s.Background(s.RGBA(0, 0, 0, 0.5)), s.Opacity(0), s.GroupHover(s.Opacity(1)), fade)
	})
	// 指针不在卡片上时，底部一层淡的黑色渐变衬住名称；移入后淡出，有截图的卡片由整张压暗接替。
	ui.Box().IgnoreInput(true).Style(
		s.Position(s.Absolute), s.Left(0), s.Right(0), s.Bottom(0), s.Height(64),
		ui.GradientFill(cardScrim), s.GroupHover(s.Opacity(0)), fade,
	)
	ui.Row().Style(s.Align(s.Center), s.Gap(6), s.ZIndex(1)).Children(func() {
		ui.Row().Style(pill, s.Align(s.Center), s.Gap(5), s.Padding(2, 7)).Children(func() {
			ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Background(func() s.Color { return act.status(p.ID).color() }))
			ui.Text(func() string { return act.status(p.ID).text() }).Style(s.FontSize(11), s.NoWrap(true))
		})
		ui.Spacer()
		ui.Button("").Label(locales.TransferFiles()).Tooltip(locales.TransferFiles()).Style(
			pill, s.TextColor(s.RGB(255, 255, 255)), s.Padding(4), s.BorderWidth(0), s.Hover(s.Background(s.RGBA(0, 0, 0, 0.65))),
			// 平时隐藏，指针移入卡片或键盘焦点落到按钮上时显示。
			s.Opacity(0), s.GroupHover(s.Opacity(1)), s.FocusVisible(s.Opacity(1)), fade,
		).OnClick(func() { act.transfer(p.ID) }).Children(func() {
			ui.Icon(folderIcon).Style(s.Width(16), s.Height(16))
		})
	})
	// 名称一直显示在左下角：平时整块下移一行，把第二行推到卡片外并隐藏；
	// 指针移入后上移回原位，第二行随之从下往上淡入。
	slide := ui.Animate(&ui.Transition{Pose: true, Opacity: true, Animation: ui.Animation{Duration: 320 * time.Millisecond}})
	shadow := ui.TextShadow(0, 1, 3, s.RGBA(0, 0, 0, 0.6)) // 亮的截图上也看得清
	ui.Column().Style(s.ZIndex(1), s.Translate(0, cardSecondLine), s.GroupHover(s.Translate(0, 0)), slide).Children(func() {
		ui.Text(p.Title()).Style(s.FontWeight(s.Bold), s.NoWrap(true), s.Ellipsis("…"), shadow)
		ui.Text(secondLine).Style(
			s.FontSize(12), s.Height(cardSecondLine), s.NoWrap(true), s.Ellipsis("…"), shadow,
			s.Opacity(0), s.GroupHover(s.Opacity(1)), slide,
		)
	})
}

// cardSecondLine 是卡片第二行的高度，也是名称在指针移入时上移的距离。
const cardSecondLine = 17

// blankShot 是截图不可用时的占位图。
var blankShot = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 1, 1)))

// 最后一项为空，表示自定义宽高。
var windowPresets = []string{"960×640", "1280×720", "1366×768", "1600×900", "1920×1080", "2560×1440", "3840×2160", ""}

// editForm 是编辑对话框正在编辑的一份副本，字段信号在打开对话框时创建。
type editForm struct {
	orig                              profiles.Profile
	viewMode                          *ui.Signal[int]
	windowSize, preset, width, height *ui.Signal[string]
	isNew                             bool
	name, host, port, user, pw        *ui.Signal[string]
	save                              *ui.Signal[bool]
	cover                             *ui.Signal[bool] // 使用桌面截图作为封面
	quality, scale, hpRes             *ui.Signal[int]  // hpRes 是 hpResChoices 下标
	codec                             *ui.Signal[int]  // 编码：0 H.264，1 HEVC；仅高性能画质使用
	err                               *ui.Signal[string]
}

func newEditForm(p profiles.Profile, isNew bool) *editForm {
	w, h := fixedWindowSize(p)
	width, height := strconv.Itoa(w), strconv.Itoa(h)
	preset := width + "×" + height
	if !slices.Contains(windowPresets, preset) {
		preset = ""
	}
	if p.ViewMode < 0 || p.ViewMode > int(fullscreen) {
		p.ViewMode = int(normalWindow)
	}
	f := &editForm{
		viewMode: ui.NewSignal(p.ViewMode), windowSize: ui.NewSignal(windowSizeMode(p)),
		preset: ui.NewSignal(preset),
		width:  ui.NewSignal(width), height: ui.NewSignal(height),
		orig: p, isNew: isNew,
		name: ui.NewSignal(p.Name), host: ui.NewSignal(p.Host), user: ui.NewSignal(p.User),
		port: ui.NewSignal(strconv.Itoa(p.EffectivePort())), pw: ui.NewSignal(""),
		save: ui.NewSignal(p.SavePassword), scale: ui.NewSignal(p.Scale),
		hpRes:   ui.NewSignal(hpResIndex(p.HPResolution)),
		quality: ui.NewSignal(0), err: ui.NewSignal(""),
		codec: ui.NewSignal(0),
		cover: ui.NewSignal(!p.NoShotCover),
	}
	switch {
	case p.HighPerformance:
		f.quality.Set(2)
	case p.Adaptive && p.VirtualDisplay:
		f.quality.Set(3)
	case p.Adaptive:
		f.quality.Set(1)
	}
	if p.HEVC {
		f.codec.Set(1)
	}
	return f
}

// validate 校验表单，返回改好的设备；校验失败时第二个返回值是错误文字。
func (f *editForm) validate() (profiles.Profile, string) {
	p := f.orig
	p.Name = strings.TrimSpace(f.name.Peek())
	p.Host = strings.TrimSpace(f.host.Peek())
	p.User = strings.TrimSpace(f.user.Peek())
	port, perr := strconv.Atoi(strings.TrimSpace(f.port.Peek()))
	switch {
	case p.Host == "":
		return p, locales.ErrHostEmpty()
	case perr != nil || port < 1 || port > 65535:
		return p, locales.ErrPortInvalid()
	case p.User == "":
		return p, locales.ErrUserEmpty()
	}
	p.Port = port
	p.ViewMode = f.viewMode.Peek()
	p.WindowSize = f.windowSize.Peek()
	if p.WindowSize == windowFixed {
		w, h := f.width.Peek(), f.height.Peek()
		if preset := f.preset.Peek(); preset != "" {
			w, h, _ = strings.Cut(preset, "×")
		}
		width, wErr := strconv.Atoi(strings.TrimSpace(w))
		height, hErr := strconv.Atoi(strings.TrimSpace(h))
		if wErr != nil || hErr != nil || !validWindowSize(width, height) {
			return p, locales.ErrWindowSize()
		}
		p.WindowWidth, p.WindowHeight = width, height
	}
	q := f.quality.Peek()
	p.Adaptive = q == 1 || q == 3
	p.HighPerformance = q == 2
	p.VirtualDisplay = q == 3
	// 缩放和分辨率各自保留，切换画质时互不丢失。
	p.Scale = min(max(f.scale.Peek(), 0), len(scaleChoices)-1)
	p.HPResolution = hpResIndex(f.hpRes.Peek())
	// 编码只在高性能时可选；其他画质保留原值。
	p.HEVC = f.codec.Peek() == 1
	p.NoShotCover = !f.cover.Peek()
	return p, ""
}

// indexSelect 将设备配置中的选项下标映射到当前语言的下拉列表。
func indexSelect(index *ui.Signal[int], labels []string, label string) {
	selected := ui.NewSignal(labels[index.Peek()])
	ui.Effect(func() {
		if i := slices.Index(labels, selected.Get()); i >= 0 {
			index.Set(i)
		}
	})
	ui.Select(selected, labels).Label(label)
}

// editDialog 构建编辑对话框的内容。
func editDialog(f *editForm, panel ui.Element, onSave, onCancel func()) {
	title := locales.ConfigureDevice()
	pwHint := locales.PasswordUnchanged()
	if f.isNew {
		title, pwHint = locales.AddDevice(), ""
	}
	panel.Label(title).Style(s.Width(520), s.MaxWidth(s.Percent(100)), s.MaxHeight(s.Percent(100)), s.Gap(12))
	ui.Text(title).Style(s.FontWeight(s.Bold), s.FontSize(17))
	ui.ScrollView().Style(s.Gap(8), s.Shrink(1), s.MinHeight(0)).Children(func() {
		// 控件保留无障碍名称，视觉标签排在左侧。宽度不足时控件换到下一行。
		field := func(label string, control func()) ui.Element {
			return ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Wrap(true)).Children(func() {
				ui.Column().Style(s.Grow(1), s.Basis(270), s.MinWidth(0), s.Shrink(1)).Children(control)
				ui.Text(label).AccessHidden(true).Style(s.Width(108), s.Order(-1))
			})
		}
		field(locales.NameOptional(), func() {
			ui.TextInput(f.name).Label(locales.Name())
		})
		field(locales.Host(), func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.TextInput(f.host).Label(locales.Host()).Style(s.Grow(1), s.Basis(0), s.MinWidth(0))
				ui.TextInput(f.port).Label(locales.Port()).Style(s.Width(80), s.Order(1))
				ui.Text(locales.Port).AccessHidden(true)
			})
		})
		field(locales.Username(), func() {
			ui.TextInput(f.user).Label(locales.Username())
		})
		field(locales.Password(), func() {
			ui.TextInput(f.pw).Password(true).Placeholder(pwHint).Label(locales.Password())
		})
		ui.Checkbox(f.save, locales.SavePassword())
		ui.Checkbox(f.cover, locales.UseShotCover())
		ui.Divider()
		ui.Text(locales.Quality).Style(s.FontWeight(s.Bold))
		// 按文案宽度分配空间，长选项在窄窗口中可以换行。
		segmented := func(label string, selected *ui.Signal[int], labels ...string) *ui.ChoiceElement {
			group := ui.Segmented(selected, labels...)
			group.Label(label).Style(s.Wrap(true))
			for i := range labels {
				group.Choice(i).Style(s.Grow(1), s.Basis(s.Auto), s.Padding(4, 6))
			}
			return group
		}
		q := segmented(locales.Quality(), f.quality, locales.QualityLossless(), "Adaptive", locales.QualityHighPerformance(), locales.QualityVirtualDisplay())
		q.Choice(0).Tooltip(locales.QualityLosslessTip())
		q.Choice(1).Tooltip(locales.QualityAdaptiveTip())
		q.Choice(2).Tooltip(locales.QualityHighPerformanceTip())
		q.Choice(3).Tooltip(locales.QualityVirtualDisplayTip())
		// 高性能和虚拟显示器按分辨率显示远端画面，缩放不起作用。
		ui.Show(func() bool { return f.quality.Get() < 2 }, func() {
			field(locales.Scale(), func() {
				labels := make([]string, len(scaleChoices))
				for i, ch := range scaleChoices {
					labels[i] = ch.label()
				}
				segmented(locales.Scale(), f.scale, labels...)
			})
		})
		ui.Show(func() bool { return f.quality.Get() == 2 }, func() {
			field(locales.Codec(), func() {
				c := ui.Segmented(f.codec, "H.264", "HEVC").FillEqually()
				c.Label(locales.Codec())
				c.Choice(0).Tooltip(locales.CodecH264Tip())
				c.Choice(1).Tooltip(locales.CodecHEVCTip())
			})
		})
		ui.Show(func() bool { return f.quality.Get() >= 2 }, func() {
			field(locales.Resolution(), func() {
				resLabels := make([]string, len(hpResChoices))
				for i, ch := range hpResChoices {
					resLabels[i] = ch.label()
				}
				indexSelect(f.hpRes, resLabels, locales.Resolution())
			})
		})

		ui.Divider()
		ui.Text(locales.SessionWindow).Style(s.FontWeight(s.Bold))
		field(locales.ViewOnConnect(), func() {
			indexSelect(f.viewMode, viewLabels(), locales.ViewOnConnect())
		})
		var revealSizes bool
		field(locales.WindowSize(), func() {
			ui.SelectNamed(f.windowSize, []string{windowRemember, windowFixed, windowMaximized}, func(size string) string {
				switch size {
				case windowFixed:
					return locales.WindowFixed()
				case windowMaximized:
					return locales.WindowMaximized()
				default:
					return locales.WindowRemember()
				}
			}).Label(locales.WindowSize()).OnChange(func() {
				revealSizes = f.windowSize.Peek() == windowFixed
			})
		})
		ui.Show(func() bool { return f.windowSize.Get() == windowFixed }, func() {
			// 仅在手动展开时滚动，打开已有配置时从表单顶部开始。
			preset := field(locales.WindowPreset(), func() {
				ui.SelectNamed(f.preset, windowPresets, func(size string) string {
					if size == "" {
						return locales.WindowCustom()
					}
					return size
				}).Label(locales.WindowPreset()).OnChange(func() {
					revealSizes = true
				})
			})
			if revealSizes {
				preset.ScrollIntoView(ui.ScrollIntoViewOptions{})
			}
			ui.Show(func() bool { return f.preset.Get() == "" }, func() {
				custom := field(locales.CustomSize(), func() {
					ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
						inputStyle := s.Of(s.Grow(1), s.Basis(0), s.MinWidth(0))
						ui.TextInput(f.width).Label(locales.WindowWidth()).Placeholder(locales.WindowWidth()).Style(inputStyle)
						ui.Text("×")
						ui.TextInput(f.height).Label(locales.WindowHeight()).Placeholder(locales.WindowHeight()).Style(inputStyle)
					})
				})
				if revealSizes {
					custom.ScrollIntoView(ui.ScrollIntoViewOptions{})
				}
			})
		})
	})
	ui.Show(func() bool { return f.err.Get() != "" }, func() {
		ui.Text(f.err).Style(s.TextColor(s.Palette.Danger))
	})
	ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
		ui.Button(locales.Cancel()).OnClick(onCancel)
		ui.PrimaryButton(locales.Save()).OnClick(onSave)
	})
}

// askForm 是连接时询问密码的对话框状态。
type askForm struct {
	submitted bool
	p         profiles.Profile
	transfer  bool
	pw        *ui.Signal[string]
	save      *ui.Signal[bool]
}

func newAskForm(p profiles.Profile, transfer bool) *askForm {
	return &askForm{p: p, transfer: transfer, pw: ui.NewSignal(""), save: ui.NewSignal(p.SavePassword)}
}

const passwordDialogWidth = 380

// askDialog 构建输入密码对话框的内容。
func askDialog(f *askForm, panel ui.Element, onConnect, onCancel func()) {
	panel.Label(locales.EnterPassword()).Style(s.Padding(20), s.Gap(12))
	title := f.p.Title()
	ui.Text(title).Tooltip(title).Style(s.FontSize(16), s.FontWeight(s.Bold), s.MaxLines(1))
	ui.TextInput(f.pw).Password(true).Placeholder(locales.Password()).OnSubmit(onConnect).Label(locales.Password()).Focus()
	ui.Checkbox(f.save, locales.SavePassword())
	ui.Row().Style(s.Grow(1), s.Align(s.End), s.Justify(s.End), s.Gap(8)).Children(func() {
		buttonSize := s.Of(s.Width(88), s.Height(34))
		ui.Button(locales.Cancel()).Style(buttonSize).OnClick(onCancel)
		ui.PrimaryButton(locales.Connect()).Style(buttonSize).OnClick(onConnect)
	})
}

// cardScrim 是卡片底部衬托名称的渐变：上端透明，下端半透明黑。
var cardScrim = ui.LinearGradient{Angle: 180, Stops: []ui.GradientStop{
	{Color: s.RGBA(0, 0, 0, 0), At: 0},
	{Color: s.RGBA(0, 0, 0, 0.14), At: 0.45}, // 起始段放缓，避免上沿出现明显的分界
	{Color: s.RGBA(0, 0, 0, 0.5), At: 1},
}}
