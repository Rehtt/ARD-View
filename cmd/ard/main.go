package main

import (
	"log"

	"github.com/egoist/mygo"
	nativeui "github.com/egoist/mygo/ui"
	"github.com/rehtt/ard/ui"
)

func main() {
	mygo.App.WhenReady(func() {
		mygo.NewWindow(mygo.WindowOptions{
			Title:   "ARD Viewer",
			Width:   960,
			Height:  640,
			Content: nativeui.View(ui.Home),
		})
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
