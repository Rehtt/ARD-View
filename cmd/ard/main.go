package main

import (
	"log"

	"github.com/Rehtt/ard-view/ui"
	"github.com/egoist/mygo"
	nativeui "github.com/egoist/mygo/ui"
)

func main() {
	mygo.App.WhenReady(func() {
		var w *mygo.Window
		w = mygo.NewWindow(mygo.WindowOptions{
			Title:   "ARD Viewer",
			Width:   960,
			Height:  640,
			Content: nativeui.View(func() { ui.Home(w) }),
		})

	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
