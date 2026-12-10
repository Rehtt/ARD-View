package frames

import (
	"image"
	"sync"
	"testing"
)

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
	x.Publish(src)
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
	x.Publish(src)
	a := x.Take()
	for v := byte(2); v <= 4; v++ {
		fill(src, v)
		x.Publish(src)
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
	if !x.Publish(src) {
		t.Fatal("首次 Publish 应返回 true")
	}
	if x.Publish(src) {
		t.Fatal("已有 pending 时应返回 false")
	}
	x.Take()
	if !x.Publish(src) {
		t.Fatal("Take 之后 Publish 应返回 true")
	}
}

func TestResize(t *testing.T) {
	x := NewExchange()
	x.Publish(image.NewRGBA(image.Rect(0, 0, 4, 4)))
	x.Publish(image.NewRGBA(image.Rect(0, 0, 8, 2)))
	got := x.Take()
	if got.Bounds() != image.Rect(0, 0, 8, 2) {
		t.Fatalf("尺寸 %v", got.Bounds())
	}
}

func TestConcurrentNoTearing(t *testing.T) {
	x := NewExchange()
	const rounds = 200
	src := image.NewRGBA(image.Rect(0, 0, 64, 64))
	var wg sync.WaitGroup
	done := make(chan struct{})
	var last byte
	var tearing bool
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
				v, ok := allEqual(f)
				if !ok {
					tearing = true
					return
				}
				last = v
			}
		}
	}()
	for i := 1; i <= rounds; i++ {
		fill(src, byte(i))
		x.Publish(src)
	}
	close(done)
	wg.Wait()
	if tearing {
		t.Fatal("取到撕裂的帧")
	}
	if f := x.Take(); f != nil {
		last, _ = allEqual(f)
	}
	if last != byte(rounds) {
		t.Fatalf("最后显示 %d，期望 %d", last, byte(rounds))
	}
}
