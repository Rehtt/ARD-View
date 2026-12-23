package ui

import (
	"slices"
	"strconv"
	"strings"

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

// cardActions 是卡片和它的右键菜单触发的操作，参数是设备 ID。
type cardActions struct {
	connect, edit, duplicate, remove func(id string)
	transfer                         func(id string)
	connected, connecting            func(id string) bool // 该设备是否正在连接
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
func deviceCard(p profiles.Profile, r ui.ListRow, act cardActions) {
	secondLine := locales.NoCredentials()
	if p.SavePassword {
		secondLine = p.User
	}
	r.Element().Style(
		ui.GradientFill(cardGradient), s.Radius(12), s.Padding(12),
		s.Align(s.Stretch), s.Justify(s.SpaceBetween), s.TextColor(s.RGB(255, 255, 255)),
	).ContextMenu(func(m *ui.Menu) {
		m.Item(locales.Connect()).OnClick(func() { act.connect(p.ID) })
		m.Separator()
		m.Item(locales.Configure()).OnClick(func() { act.edit(p.ID) })
		m.Item(locales.Duplicate()).OnClick(func() { act.duplicate(p.ID) })
		m.Item(locales.DeleteEllipsis()).OnClick(func() { act.remove(p.ID) })
	})
	ui.Row().Style(s.Align(s.Center), s.Gap(6)).Children(func() {
		ui.Text("Mac").Style(
			s.FontSize(11), s.Background(s.RGBA(0, 0, 0, 0.35)), s.Padding(2, 6), s.Radius(4),
		)
		ui.Spacer()
		ui.Show(func() bool { return act.connecting(p.ID) }, func() {
			ui.Text(locales.Connecting)
		})
		ui.Show(func() bool { return act.connected(p.ID) }, func() { ui.Text(locales.InSession) })
		ui.Button(locales.TransferFiles).Style(
			s.FontSize(11), s.TextColor(s.RGB(255, 255, 255)),
			s.Background(s.RGBA(0, 0, 0, 0.35)), s.Padding(4, 8), s.Radius(4),
		).OnClick(func() { act.transfer(p.ID) })
	})
	ui.Column().Children(func() {
		ui.Text(p.Title()).Style(s.FontWeight(s.Bold), s.NoWrap(true), s.Ellipsis("…"))
		ui.Text(secondLine).Style(s.FontSize(12), s.NoWrap(true), s.Ellipsis("…"))
	})
}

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
	quality, scale, hpRes             *ui.Signal[int] // hpRes 是 hpResChoices 下标
	codec                             *ui.Signal[int] // 编码：0 H.264，1 HEVC；仅高性能画质使用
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

// askDialog 构建输入密码对话框的内容。
func askDialog(f *askForm, panel ui.Element, onConnect, onCancel func()) {
	panel.Label(locales.EnterPassword()).Style(s.Width(340), s.Gap(8))
	ui.Text(f.p.Title()).Style(s.FontWeight(s.Bold))
	ui.TextInput(f.pw).Password(true).Placeholder(locales.Password()).OnSubmit(onConnect).Label(locales.Password()).Focus()
	ui.Checkbox(f.save, locales.SavePassword())
	ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
		ui.Button(locales.Cancel()).OnClick(onCancel)
		ui.PrimaryButton(locales.Connect()).OnClick(onConnect)
	})
}
