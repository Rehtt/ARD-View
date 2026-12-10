package frames

import (
	"bytes"
	"image"
	"sync"
	"testing"
)

func full(img *image.RGBA) []image.Rectangle { return []image.Rectangle{img.Rect} }

func fill(img *image.RGBA, v byte) {
	for i := range img.Pix {
		img.Pix[i] = v
	}
}

func allEqual(img *image.RGBA) (byte, bool) {
	v := img.Pix[0]
	for _, p := range img.Pix {
		if p != v {
			return 0, false
		}
	}
	return v, true
}

func TestPublishTake(t *testing.T) {
	x := NewExchange()
	src := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for i := range src.Pix {
		src.Pix[i] = byte(i)
	}
	x.Publish(src, full(src))
	got := x.Take()
	if got == nil || got == src {
		t.Fatalf("Take 应返回副本，得到 %p（src %p）", got, src)
	}
	if got.Rect != src.Rect || string(got.Pix) != string(src.Pix) {
		t.Fatal("像素与 src 不一致")
	}
}

func TestDisplayedBufferNotWritten(t *testing.T) {
	x := NewExchange()
	src := image.NewRGBA(image.Rect(0, 0, 4, 4))
	fill(src, 1)
	x.Publish(src, full(src))
	a := x.Take()
	for v := byte(2); v <= 4; v++ {
		fill(src, v)
		x.Publish(src, full(src))
	}
	if v, ok := allEqual(a); !ok || v != 1 {
		t.Fatalf("正在显示的缓冲被改写：%d %v", v, ok)
	}
	b := x.Take()
	if b == nil || b == a {
		t.Fatal("应取到新缓冲")
	}
	if v, ok := allEqual(b); !ok || v != 4 {
		t.Fatalf("应取到内容 4，得到 %d %v", v, ok)
	}
}

func TestNotify(t *testing.T) {
	x := NewExchange()
	if x.Take() != nil {
		t.Fatal("没有 pending 时 Take 应返回 nil")
	}
	src := image.NewRGBA(image.Rect(0, 0, 2, 2))
	if !x.Publish(src, full(src)) {
		t.Fatal("首次 Publish 应返回 true")
	}
	if x.Publish(src, full(src)) {
		t.Fatal("已有 pending 时应返回 false")
	}
	x.Take()
	if !x.Publish(src, full(src)) {
		t.Fatal("Take 之后 Publish 应返回 true")
	}
}

func TestResize(t *testing.T) {
	x := NewExchange()
	a := image.NewRGBA(image.Rect(0, 0, 4, 4))
	x.Publish(a, full(a))
	b := image.NewRGBA(image.Rect(0, 0, 8, 2))
	x.Publish(b, full(b))
	got := x.Take()
	if got.Bounds() != image.Rect(0, 0, 8, 2) {
		t.Fatalf("尺寸 %v", got.Bounds())
	}
}

// 并发测试：src 每轮把一个矩形写成本轮的值并只声明它。
// 每个像素的值只会是某一轮的编号，且取到的帧必须与"该帧对应轮次的 src 快照"一致不易判断，
// 所以这里检查：帧内每个像素 <= 最新轮次，并且最后一次 Take 的帧与 src 完全一致。
func TestConcurrentNoTearing(t *testing.T) {
	x := NewExchange()
	const rounds = 300
	src := image.NewRGBA(image.Rect(0, 0, 64, 64))
	var wg sync.WaitGroup
	done := make(chan struct{})
	var last *image.RGBA
	var bad bool
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				return
			default:
			}
			if f := x.Take(); f != nil {
				// 每个 4 字节像素的四个分量必须相同（写入按整像素进行）
				for i := 0; i < len(f.Pix); i += 4 {
					if f.Pix[i] != f.Pix[i+1] || f.Pix[i] != f.Pix[i+2] || f.Pix[i] != f.Pix[i+3] {
						bad = true
						return
					}
				}
				last = f
			}
		}
	}()
	for i := 1; i <= rounds; i++ {
		r := image.Rect(i%48, (i*7)%48, i%48+16, (i*7)%48+16)
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for xx := r.Min.X; xx < r.Max.X; xx++ {
				o := src.PixOffset(xx, y)
				copy(src.Pix[o:o+4], []byte{byte(i), byte(i), byte(i), byte(i)})
			}
		}
		x.Publish(src, []image.Rectangle{r})
	}
	close(done)
	wg.Wait()
	if bad {
		t.Fatal("取到撕裂的帧")
	}
	if f := x.Take(); f != nil {
		last = f
	}
	if last == nil || !bytes.Equal(last.Pix, src.Pix) {
		t.Fatal("最后显示的帧与 src 不一致")
	}
}

func setBlock(img *image.RGBA, r image.Rectangle, v byte) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			o := img.PixOffset(x, y)
			img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = v, v, v, v
		}
	}
}

func TestOnlyDirtyCopied(t *testing.T) {
	x := NewExchange()
	src := image.NewRGBA(image.Rect(0, 0, 10, 8))
	fill(src, 1)
	// 先轮换一圈，让三块缓冲都建好并与 src 一致
	x.Publish(src, full(src))
	x.Take()
	for i := 0; i < 3; i++ {
		x.Publish(src, nil)
		x.Take()
	}
	r1, r2 := image.Rect(1, 1, 3, 3), image.Rect(6, 4, 8, 5)
	setBlock(src, r1, 7)
	setBlock(src, r2, 8)
	setBlock(src, image.Rect(0, 7, 1, 8), 9) // 未声明
	x.Publish(src, []image.Rectangle{r1, r2})
	got := x.Take()
	if got.Pix[got.PixOffset(1, 1)] != 7 || got.Pix[got.PixOffset(7, 4)] != 8 {
		t.Fatal("脏区未复制")
	}
	if got.Pix[got.PixOffset(0, 7)] != 1 {
		t.Fatal("未声明的区域不应被复制")
	}
	if got.Pix[got.PixOffset(5, 4)] != 1 || got.Pix[got.PixOffset(3, 1)] != 1 {
		t.Fatal("脏区之外应保持旧值")
	}
}

func TestRotationCatchUp(t *testing.T) {
	x := NewExchange()
	src := image.NewRGBA(image.Rect(0, 0, 12, 12))
	x.Publish(src, full(src))
	x.Take()
	for i := 1; i <= 20; i++ {
		r := image.Rect(i%9, (i*5)%9, i%9+3, (i*5)%9+3)
		setBlock(src, r, byte(i))
		x.Publish(src, []image.Rectangle{r})
		// 每隔几轮不 Take，让 pending 被覆盖
		if i%4 == 3 {
			continue
		}
		got := x.Take()
		if got == nil || !bytes.Equal(got.Pix, src.Pix) {
			t.Fatalf("第 %d 轮取到的帧与 src 不一致", i)
		}
	}
}

func TestDirtyOverflow(t *testing.T) {
	x := NewExchange()
	src := image.NewRGBA(image.Rect(0, 0, 32, 32))
	x.Publish(src, full(src))
	x.Take()
	var rs []image.Rectangle
	for i := 0; i < maxDirty*2; i++ {
		r := image.Rect(i%30, i/4%30, i%30+2, i/4%30+2)
		setBlock(src, r, byte(i+1))
		rs = append(rs, r)
	}
	x.Publish(src, rs)
	if got := x.Take(); !bytes.Equal(got.Pix, src.Pix) {
		t.Fatal("一次超限后帧不一致")
	}
	// 多次累积
	for i := 0; i < maxDirty+5; i++ {
		r := image.Rect(i%30, 5, i%30+1, 6)
		setBlock(src, r, byte(100+i))
		x.Publish(src, []image.Rectangle{r})
		x.Take()
	}
	x.Publish(src, nil)
	x.Publish(src, nil)
	if got := x.Take(); !bytes.Equal(got.Pix, src.Pix) {
		t.Fatal("累积超限后帧不一致")
	}
}

func TestOutOfBoundsAndEmpty(t *testing.T) {
	x := NewExchange()
	src := image.NewRGBA(image.Rect(0, 0, 8, 8))
	x.Publish(src, full(src))
	x.Take()
	setBlock(src, image.Rect(6, 6, 8, 8), 5)
	x.Publish(src, []image.Rectangle{
		image.Rect(6, 6, 20, 20),
		image.Rect(-5, -5, 0, 0),
		image.Rect(3, 3, 3, 9),
		image.Rect(30, 30, 40, 40),
		{},
	})
	got := x.Take()
	if !bytes.Equal(got.Pix, src.Pix) {
		t.Fatal("越界裁剪后内容不一致")
	}
}

func TestResizeContent(t *testing.T) {
	x := NewExchange()
	a := image.NewRGBA(image.Rect(0, 0, 4, 4))
	fill(a, 1)
	x.Publish(a, full(a))
	x.Take()
	b := image.NewRGBA(image.Rect(0, 0, 9, 3))
	fill(b, 2)
	x.Publish(b, full(b))
	got := x.Take()
	if got.Rect != b.Rect || !bytes.Equal(got.Pix, b.Pix) {
		t.Fatal("尺寸变化后帧不一致")
	}
	setBlock(b, image.Rect(1, 1, 2, 2), 3)
	x.Publish(b, []image.Rectangle{image.Rect(1, 1, 2, 2)})
	if got := x.Take(); !bytes.Equal(got.Pix, b.Pix) {
		t.Fatal("尺寸变化后增量复制不一致")
	}
}

func BenchmarkPublish(bm *testing.B) {
	src := image.NewRGBA(image.Rect(0, 0, 3840, 2160))
	cases := map[string][]image.Rectangle{
		"full":  {src.Rect},
		"64x64": {image.Rect(100, 100, 164, 164)},
	}
	for name, d := range cases {
		bm.Run(name, func(bm *testing.B) {
			x := NewExchange()
			x.Publish(src, full(src))
			x.Take()
			bm.ResetTimer()
			for i := 0; i < bm.N; i++ {
				x.Publish(src, d)
				x.Take()
			}
		})
	}
}
