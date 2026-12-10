// Package input 提供鼠标输入的坐标换算和发送队列，不依赖 UI 库。
package input

import "math"

// Contain 把元素框内的点 (x, y)（DIP）换算成帧缓冲像素坐标。
// 元素框大小 boxW×boxH（DIP），图像按 Contain 方式等比缩放并居中显示，帧缓冲 fbW×fbH 像素。
// inside 表示该点落在图像显示区域内（不含黑边）。返回的坐标总是夹在 [0, fbW-1]×[0, fbH-1] 内。
//
// 摆放规则依据 mygo ui/image.go 的 fitIn：Contain 时 scale = min(box.W/w, box.H/h)，
// 不限制放大，图像在框内居中（x = box.X + (box.W-w*scale)/2）。
func Contain(x, y, boxW, boxH float32, fbW, fbH int) (px, py int, inside bool) {
	if boxW <= 0 || boxH <= 0 || fbW <= 0 || fbH <= 0 {
		return 0, 0, false
	}
	w, h := float64(fbW), float64(fbH)
	scale := math.Min(float64(boxW)/w, float64(boxH)/h)
	ox := (float64(boxW) - w*scale) / 2
	oy := (float64(boxH) - h*scale) / 2
	fx := (float64(x) - ox) / scale
	fy := (float64(y) - oy) / scale
	inside = fx >= 0 && fx < w && fy >= 0 && fy < h
	px = clamp(int(math.Floor(fx)), fbW)
	py = clamp(int(math.Floor(fy)), fbH)
	return px, py, inside
}

func clamp(v, n int) int {
	return max(0, min(v, n-1))
}
