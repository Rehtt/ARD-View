package ui

import (
	"errors"
	"image"
	"image/color"
	"testing"

	"github.com/Rehtt/ard-view/decode"
	"github.com/Rehtt/ard-view/ui/locales"
	"github.com/egoist/mygo/ui"
)

func TestThumbRGBA(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 1600, 1200))
	for y := range 1200 {
		for x := range 1600 {
			c := color.RGBA{R: 200, G: 10, B: 30, A: 255}
			if x >= 800 {
				c = color.RGBA{R: 10, G: 20, B: 220, A: 255}
			}
			src.SetRGBA(x, y, c)
		}
	}
	got := thumbRGBA(src)
	// 4:3 的画面要盖住 400×240，按宽度缩到 400×300。
	if got.Rect.Dx() != 400 || got.Rect.Dy() != 300 {
		t.Fatalf("截图尺寸 %v，期望 400×300", got.Rect.Size())
	}
	if l, r := got.RGBAAt(10, 150), got.RGBAAt(390, 150); l != (color.RGBA{200, 10, 30, 255}) || r != (color.RGBA{10, 20, 220, 255}) {
		t.Fatalf("左右颜色 %v %v", l, r)
	}
	small := image.NewRGBA(image.Rect(0, 0, 8, 6))
	if got := thumbRGBA(small); got.Rect != small.Rect {
		t.Fatalf("小画面不应放大：%v", got.Rect)
	}
	if thumbRGBA(nil) != nil || thumbYUV(nil) != nil {
		t.Fatal("没有帧时应返回 nil")
	}
}

func TestThumbYUV(t *testing.T) {
	const w, h = 16, 8
	near := func(c color.RGBA, r, g, b int) bool {
		d := func(a uint8, b int) bool { return int(a)-b <= 3 && b-int(a) <= 3 }
		return d(c.R, r) && d(c.G, g) && d(c.B, b)
	}
	// BT.709 有限范围：白 (235,128,128)，纯红 (63,102,240)。
	for _, tc := range []struct {
		name    string
		y, u, v byte
		r, g, b int
	}{{"白", 235, 128, 128, 255, 255, 255}, {"红", 63, 102, 240, 255, 0, 0}, {"黑", 16, 128, 128, 0, 0, 0}} {
		nv12 := &decode.YUVFrame{Width: w, Height: h, Format: decode.NV12, Matrix: decode.BT709, Strides: [3]int{w, w}}
		i420 := &decode.YUVFrame{Width: w, Height: h, Format: decode.I420, Matrix: decode.BT709, Strides: [3]int{w, w / 2, w / 2}}
		nv12.Planes[0], i420.Planes[0] = make([]byte, w*h), make([]byte, w*h)
		nv12.Planes[1] = make([]byte, w*h/2)
		i420.Planes[1], i420.Planes[2] = make([]byte, w*h/4), make([]byte, w*h/4)
		for i := range w * h {
			nv12.Planes[0][i], i420.Planes[0][i] = tc.y, tc.y
		}
		for i := range w * h / 4 {
			nv12.Planes[1][2*i], nv12.Planes[1][2*i+1] = tc.u, tc.v
			i420.Planes[1][i], i420.Planes[2][i] = tc.u, tc.v
		}
		for _, f := range []*decode.YUVFrame{nv12, i420} {
			got := thumbYUV(f)
			if got.Rect.Dx() != w || got.Rect.Dy() != h || !near(got.RGBAAt(w-1, h-1), tc.r, tc.g, tc.b) {
				t.Fatalf("%s（格式 %d）：尺寸 %v，颜色 %v", tc.name, f.Format, got.Rect.Size(), got.RGBAAt(w-1, h-1))
			}
		}
	}
}

// cardImages 数出首页上的图像元素：只有带截图的卡片有，断开后截图保留。
func cardImages(tt *appTester) int {
	n := 0
	for _, info := range tt.home.AccessAll() {
		if info.Role == ui.RoleImage {
			n++
		}
	}
	return n
}

func TestHomeCardStatusAndShot(t *testing.T) {
	tt, dialed, reply := setup(t)
	defer tt.Close()
	if !tt.HasExactText(locales.StatusIdle()) || cardImages(tt) != 0 {
		t.Fatalf("未连接的卡片应显示 %q 且没有截图：%q", locales.StatusIdle(), tt.Texts())
	}
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	withFrame(t, tt, r, 80, 60)
	backToHome(tt)
	if !tt.home.HasExactText(locales.InSession()) || cardImages(tt) != 1 {
		t.Fatalf("会话中的卡片应显示 %q 和截图（%d 张）：%q", locales.InSession(), cardImages(tt), tt.home.Texts())
	}
	r.errs <- errors.New("掉线")
	until(t, tt, "断开后显示错误", func() bool { return tt.home.HasExactText(locales.StatusError()) })
	if cardImages(tt) != 1 {
		t.Fatal("断开后卡片应保留最后一张截图")
	}
	// 再次连接后错误状态清除。
	connectCard(t, tt, dialed, reply, "mac.local")
	backToHome(tt)
	if tt.home.HasExactText(locales.StatusError()) || !tt.home.HasExactText(locales.InSession()) {
		t.Fatalf("重新连接后应显示 %q：%q", locales.InSession(), tt.home.Texts())
	}
}
