package ui

import (
	"bytes"
	"image"
	"image/jpeg"
	"sync"
	"time"

	"github.com/Rehtt/ard-view/decode"
	"github.com/egoist/mygo/ui"
)

// 设备卡片上的会话截图：先盖住 thumbW×thumbH（卡片 200×120 DIP 的两倍），再由卡片按 Cover 裁剪。
const (
	thumbW, thumbH = 400, 240
	// thumbInterval 是截图的刷新间隔。
	thumbInterval = 30 * time.Second
)

// thumbnail 把 w×h 的画面缩小成截图，at 返回源像素的 RGB（0 到 255）。
// 每个目标像素取 3×3 个采样点的平均值；画面比截图小时按原尺寸输出。
func thumbnail(w, h int, at func(x, y int) (r, g, b int)) *image.RGBA {
	if w <= 0 || h <= 0 {
		return nil
	}
	scale := min(1, max(float64(thumbW)/float64(w), float64(thumbH)/float64(h)))
	dw, dh := max(1, int(float64(w)*scale)), max(1, int(float64(h)*scale))
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	const n = 3
	for dy := range dh {
		for dx := range dw {
			var r, g, b int
			for sy := range n {
				y := min(h-1, (dy*n+sy)*h/(dh*n))
				for sx := range n {
					x := min(w-1, (dx*n+sx)*w/(dw*n))
					pr, pg, pb := at(x, y)
					r, g, b = r+pr, g+pg, b+pb
				}
			}
			i := out.PixOffset(dx, dy)
			out.Pix[i], out.Pix[i+1], out.Pix[i+2], out.Pix[i+3] = uint8(r/(n*n)), uint8(g/(n*n)), uint8(b/(n*n)), 255
		}
	}
	return out
}

// thumbRGBA 从帧缓冲生成截图。只在主线程调用：显示中的帧在下一次取帧前不会被写。
func thumbRGBA(src *image.RGBA) *image.RGBA {
	if src == nil {
		return nil
	}
	return thumbnail(src.Rect.Dx(), src.Rect.Dy(), func(x, y int) (int, int, int) {
		i := y*src.Stride + x*4
		return int(src.Pix[i]), int(src.Pix[i+1]), int(src.Pix[i+2])
	})
}

// thumbYUV 从解码出的 NV12/I420 帧生成截图。
func thumbYUV(f *decode.YUVFrame) *image.RGBA {
	if f == nil || len(f.Planes[0]) == 0 {
		return nil
	}
	// 系数按矩阵和量化范围取：亮度增益，以及 V→R、U→G、V→G、U→B。
	yOff, yGain := 16.0, 255.0/219
	cr, cgu, cgv, cb := 1.5748, 0.1873, 0.4681, 1.8556
	if f.Matrix == decode.BT601 {
		cr, cgu, cgv, cb = 1.402, 0.3441, 0.7141, 1.772
	}
	if f.FullRange {
		yOff, yGain = 0, 1
	} else {
		const c = 255.0 / 224
		cr, cgu, cgv, cb = cr*c, cgu*c, cgv*c, cb*c
	}
	clamp := func(v float64) int { return int(min(255, max(0, v+0.5))) }
	return thumbnail(f.Width, f.Height, func(x, y int) (int, int, int) {
		yy := (float64(f.Planes[0][y*f.Strides[0]+x]) - yOff) * yGain
		var u, v float64
		if f.Format == decode.NV12 {
			i := (y/2)*f.Strides[1] + (x/2)*2
			u, v = float64(f.Planes[1][i])-128, float64(f.Planes[1][i+1])-128
		} else {
			u = float64(f.Planes[1][(y/2)*f.Strides[1]+x/2]) - 128
			v = float64(f.Planes[2][(y/2)*f.Strides[2]+x/2]) - 128
		}
		return clamp(yy + cr*v), clamp(yy - cgu*u - cgv*v), clamp(yy + cb*u)
	})
}

// thumb 从正在显示的帧生成截图，没有帧时返回 nil。只在主线程调用。
func (l *latestFrame) thumb() *image.RGBA {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.displayed != nil {
		return thumbYUV(l.displayed)
	}
	return thumbRGBA(l.shownRGBA)
}

// startShots 在第一帧到达后截一张图，之后每 thumbInterval 再截一张，交给 onShot。
// grab 返回当前画面的截图；会话关闭后停止。
func (a *activeSession) startShots(c *ui.Context, grab func() *image.RGBA, onShot func(*image.RGBA)) {
	a.shoot = func() {
		if a.closed {
			return
		}
		if a.cancelShot != nil {
			a.cancelShot()
		}
		if img := grab(); img != nil {
			onShot(img)
		}
		a.cancelShot = c.After(thumbInterval, a.shoot)
	}
}

// shotStore 是 Store 可选实现的接口：把设备卡片的截图存到磁盘，重启后还能显示。
// 这些方法都不在主线程调用。
type shotStore interface {
	LoadShot(id string) ([]byte, error) // 没有时返回空数据或错误
	SaveShot(id string, jpeg []byte) error
	DeleteShot(id string) error
}

// shotWriter 在后台 goroutine 里把截图编码成 JPEG 并写盘。每台设备只保留最新的一次操作，
// 图为 nil 表示删除。store 为 nil 时什么也不做。
type shotWriter struct {
	store   shotStore
	mu      sync.Mutex
	pending map[string]*image.RGBA
	wake    chan struct{} // 容量 1
	done    chan struct{}
	stopped chan struct{}
}

func newShotWriter(store shotStore) *shotWriter {
	w := &shotWriter{
		store: store, pending: make(map[string]*image.RGBA),
		wake: make(chan struct{}, 1), done: make(chan struct{}), stopped: make(chan struct{}),
	}
	if store == nil {
		return w
	}
	go func() {
		defer close(w.stopped)
		for {
			select {
			case <-w.done:
				w.flush()
				return
			case <-w.wake:
				w.flush()
			}
		}
	}()
	return w
}

// put 登记一次写入（img 不为 nil）或删除（img 为 nil）。img 交出后不能再改动。
func (w *shotWriter) put(id string, img *image.RGBA) {
	if w.store == nil {
		return
	}
	w.mu.Lock()
	w.pending[id] = img
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// flush 写出登记的操作，出错忽略：截图丢了只是卡片回到默认背景。
func (w *shotWriter) flush() {
	w.mu.Lock()
	ops := w.pending
	w.pending = make(map[string]*image.RGBA)
	w.mu.Unlock()
	for id, img := range ops {
		if img == nil {
			_ = w.store.DeleteShot(id)
			continue
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err == nil {
			_ = w.store.SaveShot(id, buf.Bytes())
		}
	}
}

// close 写出剩下的操作后停止，最多等 2 秒。
func (w *shotWriter) close() {
	if w.store == nil {
		return
	}
	close(w.done)
	select {
	case <-w.stopped:
	case <-time.After(2 * time.Second):
	}
}

// decodeShot 把磁盘上的截图解码成位图用的图像，数据损坏时返回 nil。
func decodeShot(data []byte) image.Image {
	if len(data) == 0 {
		return nil
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		return nil
	}
	return img
}
