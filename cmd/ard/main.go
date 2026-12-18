package main

import (
	"log"

	"github.com/Rehtt/ard-view/ui"
	"github.com/egoist/mygo"
	nativeui "github.com/egoist/mygo/ui"
)

func main() {
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}

	var w *mygo.Window
	mygo.App.WhenReady(func() {
		w = mygo.NewWindow(mygo.WindowOptions{
			Title:   "ARD Viewer",
			Width:   960,
			Height:  640,
			Content: nativeui.View(func() { ui.Home(w) }),
		})
	})
	mygo.App.OnSecondInstance(func(_ []string, _ string) {
		if w == nil {
			return
		}
		w.Show()
		if w.IsMinimized() {
			w.Restore()
		}
		w.Focus()
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
