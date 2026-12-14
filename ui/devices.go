package ui

import (
	"strconv"
	"strings"

	"github.com/Rehtt/ard-view/internal/profiles"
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
	connecting                       func(id string) bool // 该设备是否正在连接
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
	secondLine := "无凭据"
	if p.SavePassword {
		secondLine = p.User
	}
	r.Element().Style(
		ui.GradientFill(cardGradient), s.Radius(12), s.Padding(12),
		s.Align(s.Stretch), s.Justify(s.SpaceBetween), s.TextColor(s.RGB(255, 255, 255)),
	).ContextMenu(func(m *ui.Menu) {
		m.Item("连接").OnClick(func() { act.connect(p.ID) })
		m.Separator()
		m.Item("配置…").OnClick(func() { act.edit(p.ID) })
		m.Item("复制").OnClick(func() { act.duplicate(p.ID) })
		m.Item("删除…").OnClick(func() { act.remove(p.ID) })
	})
	ui.Row().Style(s.Align(s.Center)).Children(func() {
		ui.Text("Mac").Style(
			s.FontSize(11), s.Background(s.RGBA(0, 0, 0, 0.35)), s.Padding(2, 6), s.Radius(4),
		)
		ui.Spacer()
		ui.Show(func() bool { return act.connecting(p.ID) }, func() {
			ui.Spinner().Label("连接中").Style(s.TextColor(s.RGB(255, 255, 255)))
		})
	})
	ui.Column().Children(func() {
		ui.Text(p.Title()).Style(s.FontWeight(s.Bold), s.NoWrap(true), s.Ellipsis("…"))
		ui.Text(secondLine).Style(s.FontSize(12), s.NoWrap(true), s.Ellipsis("…"))
	})
}

// editForm 是编辑对话框正在编辑的一份副本，字段信号在打开对话框时创建。
type editForm struct {
	orig                       profiles.Profile
	isNew                      bool
	name, host, port, user, pw *ui.Signal[string]
	save                       *ui.Signal[bool]
	quality, scale             *ui.Signal[int]
	err                        *ui.Signal[string]
}

func newEditForm(p profiles.Profile, isNew bool) *editForm {
	f := &editForm{
		orig: p, isNew: isNew,
		name: ui.NewSignal(p.Name), host: ui.NewSignal(p.Host), user: ui.NewSignal(p.User),
		port: ui.NewSignal(strconv.Itoa(p.EffectivePort())), pw: ui.NewSignal(""),
		save: ui.NewSignal(p.SavePassword), scale: ui.NewSignal(p.Scale),
		quality: ui.NewSignal(0), err: ui.NewSignal(""),
	}
	switch {
	case p.HighPerformance:
		f.quality.Set(2)
	case p.Adaptive:
		f.quality.Set(1)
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
		return p, "主机不能为空"
	case perr != nil || port < 1 || port > 65535:
		return p, "端口必须是 1 到 65535 的整数"
	case p.User == "":
		return p, "用户名不能为空"
	}
	p.Port = port
	p.Adaptive = f.quality.Peek() == 1
	p.HighPerformance = f.quality.Peek() == 2
	p.Scale = min(max(f.scale.Peek(), 0), len(scaleChoices)-1)
	return p, ""
}

// editDialog 构建编辑对话框的内容。
func editDialog(f *editForm, panel ui.Element, onSave, onCancel func()) {
	title := "配置设备"
	pwHint := "不修改"
	if f.isNew {
		title, pwHint = "添加设备", "密码"
	}
	panel.Label(title).Style(s.Width(380), s.Gap(8))
	ui.Text(title).Style(s.FontWeight(s.Bold))
	ui.TextInput(f.name).Placeholder("名称（可空）").Label("名称")
	ui.TextInput(f.host).Placeholder("主机").Label("主机")
	ui.TextInput(f.port).Placeholder("端口").Label("端口")
	ui.TextInput(f.user).Placeholder("用户名").Label("用户名")
	ui.TextInput(f.pw).Password(true).Placeholder(pwHint).Label("密码")
	ui.Checkbox(f.save, "保存密码")
	ui.Segmented(f.quality, "无损", "Adaptive", "高性能").Label("画质")
	labels := make([]string, len(scaleChoices))
	for i, ch := range scaleChoices {
		labels[i] = ch.label
	}
	ui.Segmented(f.scale, labels...).Label("缩放")
	ui.Show(func() bool { return f.err.Get() != "" }, func() {
		ui.Text(f.err).Style(s.TextColor(s.Palette.Danger))
	})
	ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
		ui.Button("取消").OnClick(onCancel)
		ui.PrimaryButton("保存").OnClick(onSave)
	})
}

// askForm 是连接时询问密码的对话框状态。
type askForm struct {
	p    profiles.Profile
	pw   *ui.Signal[string]
	save *ui.Signal[bool]
}

func newAskForm(p profiles.Profile) *askForm {
	return &askForm{p: p, pw: ui.NewSignal(""), save: ui.NewSignal(p.SavePassword)}
}

// askDialog 构建输入密码对话框的内容。
func askDialog(f *askForm, panel ui.Element, onConnect, onCancel func()) {
	panel.Label("输入密码").Style(s.Width(340), s.Gap(8))
	ui.Text(f.p.Title()).Style(s.FontWeight(s.Bold))
	ui.TextInput(f.pw).Password(true).Placeholder("密码").OnSubmit(onConnect).Label("密码").Focus()
	ui.Checkbox(f.save, "保存密码")
	ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
		ui.Button("取消").OnClick(onCancel)
		ui.PrimaryButton("连接").OnClick(onConnect)
	})
}
