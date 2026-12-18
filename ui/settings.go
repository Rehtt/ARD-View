package ui

import (
	"github.com/Rehtt/ard-view/internal/profiles"
	"github.com/Rehtt/ard-view/ui/locales"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/i18n"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 包装 mygo.App 的语言和版本接口，测试中替换。
var (
	setLocale    = func(tag string) { mygo.App.SetLocale(tag) }
	chosenLocale = func() string { return mygo.App.ChosenLocale() }
	appVersion   = func() string { return mygo.App.Version() }
)

// repoURL 是项目仓库地址，显示在设置对话框里。
const repoURL = "https://github.com/Rehtt/ard-view"

// settingsLanguages 是语言选项，按自称显示；"" 表示跟随系统。
var settingsLanguages = []string{"en", "zh-Hans", "zh-Hant"}

// settingsDialog 构建设置对话框的内容：语言、主界面关闭行为、版本和关闭按钮。
func settingsDialog(panel ui.Element, closeAction string, onCloseActionChange func(string), onClose func()) {
	panel.Label(locales.Settings()).Style(s.Width(340), s.Gap(8))
	ui.Text(locales.Settings).Style(s.FontWeight(s.Bold))
	ui.Text(locales.SettingsLanguage)
	chosen := chosenLocale()
	sel := ui.NewSignal(chosen)
	applied := chosen
	ui.Watch(sel.Get, func(v, _ string) {
		if v == applied {
			return
		}
		applied = v
		setLocale(v)
	})
	ui.RadioGroup(func() {
		ui.Radio(sel, "", locales.SettingsFollowSystem())
		for _, tag := range settingsLanguages {
			ui.Radio(sel, tag, i18n.Autonym(tag))
		}
	}).Label(locales.SettingsLanguage())
	ui.Text(locales.SettingsCloseAction)
	closeChoice := ui.NewSignal(closeAction)
	ui.Watch(closeChoice.Get, func(action, _ string) { onCloseActionChange(action) })
	ui.RadioGroup(func() {
		ui.Radio(closeChoice, profiles.CloseActionAsk, locales.CloseActionAsk())
		ui.Radio(closeChoice, profiles.CloseActionTray, locales.MinimizeToTray())
		ui.Radio(closeChoice, profiles.CloseActionQuit, locales.QuitApp())
	}).Label(locales.SettingsCloseAction())
	ui.Text(func() string {
		if v := appVersion(); v != "" {
			return locales.SettingsVersion(v)
		}
		return locales.SettingsVersionDev()
	})
	ui.Link(repoURL, repoURL)
	ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
		ui.PrimaryButton(locales.Close).OnClick(onClose)
	})
}
