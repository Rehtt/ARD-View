package ui

import (
	"image"

	"github.com/Rehtt/ard-view/internal/input"
	"github.com/Rehtt/ard-view/internal/session"
	"github.com/Rehtt/ard-view/ui/locales"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type cursorShape struct {
	bitmap                    *ui.Bitmap
	hotX, hotY, width, height float32
}

func (a *activeSession) updateCursor(cursors []session.CursorImage, layout *session.Layout) {
	if a.closed {
		return
	}
	if layout != nil {
		if a.hp && layout.PixelWidth > 0 && layout.PixelHeight > 0 {
			a.layoutPx = image.Pt(layout.PixelWidth, layout.PixelHeight)
		}
		a.effScale = 1
		if layout.Scale > 0 {
			a.effScale = layout.Scale
		}
		ratio := float32(1)
		if layout.PixelWidth != 0 && layout.PointsWidth != 0 {
			ratio = float32(layout.PixelWidth) / float32(layout.PointsWidth)
		}
		a.ratio.Set(ratio)
		a.displays = selectableDisplays(layout.Displays)
		a.displayN.Set(len(a.displays))
		if a.haveLayout && a.curDisplay.Peek() != layout.CurrentDisplay {
			a.displayMove = true // 帧缓冲换了尺寸，帧到达后按适应窗口重新计算
		}
		a.haveLayout = true
		a.curDisplay.Set(layout.CurrentDisplay)
	}
	for _, cursor := range cursors {
		shape := a.cursorCache[cursor.CacheID]
		if cursor.Store {
			if cursor.Image == nil {
				continue
			}
			if shape == nil && len(a.cursorCache) >= 256 {
				clear(a.cursorCache)
			}
			shape = &cursorShape{bitmap: ui.NewBitmap(cursor.Image),
				hotX: float32(cursor.HotX), hotY: float32(cursor.HotY),
				width: float32(cursor.Width), height: float32(cursor.Height)}
			a.cursorCache[cursor.CacheID] = shape
		}
		if shape != nil {
			a.cursor.Set(shape)
		}
	}
}

func (a *activeSession) cursorOverlay() {
	boxSize := a.img.Size()
	geometry := ui.NewMemo(func() ui.Rect {
		shape := a.cursor.Get()
		if shape == nil {
			return ui.Rect{}
		}
		fb, box, pointer := a.fbSize.Get(), boxSize.Get(), a.pointer.Get()
		_, _, inside := input.Contain(pointer.X, pointer.Y, box.Width, box.Height, fb.X, fb.Y)
		if !inside {
			return ui.Rect{}
		}
		scale := min(box.Width/float32(fb.X), box.Height/float32(fb.Y))
		k := a.ratio.Get() * scale
		return ui.Rect{X: pointer.X - shape.hotX*k, Y: pointer.Y - shape.hotY*k, W: shape.width * k, H: shape.height * k}
	})
	visible := ui.NewMemo(func() bool { return geometry.Get().W > 0 })
	a.img.Style(s.Cursor(func() s.CursorShape {
		if visible.Get() {
			return s.CursorNone
		}
		return s.CursorDefault
	}))
	ui.Show(visible, func() {
		ui.Image(func() ui.ImageSource { return a.cursor.Get().bitmap }).Fit(ui.Contain).Label(locales.RemoteCursor).IgnoreInput(true).Style(
			s.Position(s.Absolute),
			s.Left(func() float32 { return geometry.Get().X }), s.Top(func() float32 { return geometry.Get().Y }),
			s.Width(func() float32 { return geometry.Get().W }), s.Height(func() float32 { return geometry.Get().H }),
		)
	})
}
