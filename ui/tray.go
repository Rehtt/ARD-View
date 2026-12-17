package ui

import (
	"github.com/Rehtt/ard-view/internal/profiles"
	"github.com/Rehtt/ard-view/resources"
	"github.com/Rehtt/ard-view/ui/locales"
	"github.com/egoist/mygo"
)

type systemTray interface {
	SetMenu(*mygo.Menu)
	Destroy()
}

func newNativeTray() (systemTray, error) {
	return mygo.NewTray(mygo.TrayOptions{ID: "com.rehtt.ard", Icon: resources.IconPNG, ToolTip: "ARD Viewer"})
}

func trayMenu(msg locales.Messages, list []profiles.Profile, show func(), connect func(string), quit func()) *mygo.Menu {
	devices := make([]*mygo.MenuItem, 0, len(list))
	for _, p := range list {
		devices = append(devices, &mygo.MenuItem{ID: p.ID, Label: p.Title(), Click: func(item *mygo.MenuItem, _ *mygo.Window) { connect(item.ID) }})
	}
	return mygo.NewMenu([]*mygo.MenuItem{
		{Label: msg.ShowMainWindow(), Click: func(*mygo.MenuItem, *mygo.Window) { show() }},
		{Label: msg.QuickConnect(), Disabled: len(devices) == 0, Submenu: devices},
		{Label: msg.QuitApp(), Click: func(*mygo.MenuItem, *mygo.Window) { quit() }},
	})
}

type closePrompt int

const (
	noClosePrompt closePrompt = iota
	chooseHideOrQuit
	confirmDisconnect
)
