// genicon 生成应用图标 resources/icon.png（1024×1024）。
// 用法：在仓库根目录运行 go run ./tools/genicon。输出是确定的。
package main

import (
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
)

const size = 1024

// 渐变色标，与 ui/devices.go 的 cardGradient 一致。
var stops = [3][3]float64{{0x5b, 0x5f, 0xc7}, {0x8b, 0x3a, 0x8f}, {0xc2, 0x18, 0x5b}}

// gradient 返回 135° 线性渐变在 (x, y) 处的颜色。
func gradient(x, y float64) [3]float64 {
	t := (x + y) / (2 * size)
	i, u := 0, t*2
	if t > 0.5 {
		i, u = 1, t*2-1
	}
	var c [3]float64
	for k := range c {
		c[k] = stops[i][k] + (stops[i+1][k]-stops[i][k])*u
	}
	return c
}

// rrDist 返回点到圆角矩形的有符号距离（内部为负）。
func rrDist(px, py, cx, cy, hw, hh, r float64) float64 {
	qx := math.Abs(px-cx) - hw + r
	qy := math.Abs(py-cy) - hh + r
	return math.Hypot(math.Max(qx, 0), math.Max(qy, 0)) + math.Min(math.Max(qx, qy), 0) - r
}

// cover 把距离转成 1 像素宽的抗锯齿覆盖率。
func cover(d float64) float64 { return math.Min(math.Max(0.5-d, 0), 1) }

func main() {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for yi := 0; yi < size; yi++ {
		for xi := 0; xi < size; xi++ {
			x, y := float64(xi)+0.5, float64(yi)+0.5
			a := cover(rrDist(x, y, 512, 512, 512, 512, 220))
			if a == 0 {
				continue
			}
			c := gradient(x, y)
			// 显示器：外框、支架、底座。
			outer := rrDist(x, y, 512, 430, 300, 200, 60)
			inner := rrDist(x, y, 512, 430, 244, 144, 20)
			w := math.Min(cover(outer), 1-cover(inner))
			w = math.Max(w, cover(rrDist(x, y, 512, 668, 40, 36, 0)))
			w = math.Max(w, cover(rrDist(x, y, 512, 740, 150, 24, 24)))
			for k := range c {
				c[k] = c[k]*(1-w) + 255*w
			}
			img.SetNRGBA(xi, yi, color.NRGBA{uint8(c[0] + 0.5), uint8(c[1] + 0.5), uint8(c[2] + 0.5), uint8(a*255 + 0.5)})
		}
	}
	f, err := os.Create("resources/icon.png")
	if err != nil {
		log.Fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		log.Fatal(err)
	}
	if err := f.Close(); err != nil {
		log.Fatal(err)
	}
}
