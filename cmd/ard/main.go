package main

import (
	"log"

	"github.com/Rehtt/ard-view/ui"
	"github.com/egoist/mygo"
	nativeui "github.com/egoist/mygo/ui"
)

func main() {
	mygo.App.WhenReady(func() {
		w := mygo.NewWindow(mygo.WindowOptions{
			Title:   "ARD Viewer",
			Width:   960,
			Height:  640,
			Content: nativeui.View(ui.Home),
		})
		ui.SetWindowHandle(w.NativeHandle)
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
