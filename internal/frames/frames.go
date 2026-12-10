// Package frames 在读 goroutine 和 UI 主线程之间交接画面帧，只依赖标准库。
package frames

import (
	"image"
	"sync"
)

// maxDirty 是每块缓冲脏区列表的长度上限，超过后改记为整帧脏。
const maxDirty = 64

// Exchange 在读 goroutine 和 UI 主线程之间交接帧。
//
// 它持有三块缓冲，角色分别是：显示（已交给 UI，下一次 Take 之前永远不能写）、
// pending（最新的待显示帧）、空闲。角色由 mu 保护。
// Publish 只能由一个读 goroutine 调用，Take 只能由 UI 主线程调用。
//
// 每块缓冲各记一份脏区列表：该缓冲相对 src 还没同步的区域。
// 脏区列表只由调用 Publish 的读 goroutine 读写，不加锁。
type Exchange struct {
	mu      sync.Mutex
	bufs    [3]*image.RGBA
	display int // 正在显示的缓冲下标，-1 表示还没有
	pending int // 待取走的缓冲下标，-1 表示没有

	dirty [3][]image.Rectangle // 仅 Publish 的调用者访问
}

func NewExchange() *Exchange {
	return &Exchange{display: -1, pending: -1}
}

// Publish 由读 goroutine 在一条带像素（或尺寸变化）的 Update 之后调用。
// dirty 是 src 自上一次 Publish 以来写过的区域（src 的像素坐标）；
// 它会与 src.Rect 求交，空矩形被丢弃，并记入全部三块缓冲的脏区列表
// （显示中和 pending 的缓冲只记账不写，下次被选为目标时补上）。
// 随后选出一块既不是正在显示、也不是 pending 的缓冲，只复制它的脏区
// （首次或尺寸变化时重建并整帧复制），再把它设为新的 pending；
// 原来未被取走的 pending 成为空闲缓冲。
// 某块缓冲的脏区超过 maxDirty 个矩形时改记为整帧脏。
// 复制在锁外进行：被选中的缓冲此时 UI 不会碰它。src 只由调用者访问，不需要加锁。
//
// 返回 true 表示此前没有 pending 帧，调用者应通知 UI 调用 Take；
// 返回 false 表示已有通知在路上，UI 取帧时会拿到最新的一帧。
func (x *Exchange) Publish(src *image.RGBA, dirty []image.Rectangle) bool {
	for i := range x.dirty {
		for _, r := range dirty {
			r = r.Intersect(src.Rect)
			if r.Empty() {
				continue
			}
			x.dirty[i] = append(x.dirty[i], r)
			if len(x.dirty[i]) > maxDirty {
				x.dirty[i] = append(x.dirty[i][:0], src.Rect)
			}
		}
	}

	x.mu.Lock()
	idx := 0
	for idx == x.display || idx == x.pending {
		idx++
	}
	buf := x.bufs[idx]
	x.mu.Unlock()

	if buf == nil || buf.Rect != src.Rect {
		buf = image.NewRGBA(src.Rect)
		copy(buf.Pix, src.Pix)
	} else {
		for _, r := range x.dirty[idx] {
			n := r.Dx() * 4
			for y := r.Min.Y; y < r.Max.Y; y++ {
				off := src.PixOffset(r.Min.X, y)
				copy(buf.Pix[off:off+n], src.Pix[off:off+n])
			}
		}
	}
	x.dirty[idx] = x.dirty[idx][:0]

	x.mu.Lock()
	defer x.mu.Unlock()
	x.bufs[idx] = buf
	notify := x.pending < 0
	x.pending = idx
	return notify
}

// Take 由 UI 主线程调用，取走 pending 帧并记为正在显示，原来显示的缓冲变为空闲。
// 没有 pending 帧时返回 nil。
func (x *Exchange) Take() *image.RGBA {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.pending < 0 {
		return nil
	}
	x.display = x.pending
	x.pending = -1
	return x.bufs[x.display]
}
