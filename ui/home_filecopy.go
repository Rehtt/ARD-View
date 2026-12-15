package ui

import (
	"github.com/Rehtt/ard-view/internal/profiles"
	"github.com/Rehtt/ard-view/ui/locales"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type homeFileTransfer struct {
	*fileTransfers
	profile profiles.Profile
}

func (a *homeFileTransfer) close() {
	a.fileTransfers.close()
	_ = a.remote.Close()
}

func (a *homeFileTransfer) read(c *ui.Context, lost func(error)) {
	for {
		u, err := a.remote.ReadUpdate()
		if err != nil {
			c.Post(func() { lost(err) })
			return
		}
		a.files.deliver(u.FileCopy)
	}
}

func (a *homeFileTransfer) dialog(c *ui.Context, panel ui.Element) {
	panel.Label(locales.FileTransferTitle()).Style(s.Width(420), s.Gap(8))
	ui.Text(locales.FileTransferTitle()).Style(s.FontWeight(s.Bold))
	ui.Text(a.profile.Title()).Style(s.BreakAll(true), s.Width(s.Fill))
	a.transferDetails()
	ui.Show(a.downloadOpen.Get, func() { a.downloadFields(c) })
	ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
		busy := func() bool { return a.choosing.Get() || a.downloadOpen.Get() }
		ui.Button(locales.UploadFiles()).Disabled(busy).OnClick(func() { a.chooseUpload(c) })
		ui.Button(locales.DownloadFile()).Disabled(busy).OnClick(a.openDownload)
		a.closeButton()
	})
}
