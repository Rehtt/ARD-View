package decode

import (
	"bytes"
	"compress/gzip"
	"embed"
	"image"
	"io"
	"testing"
)

//go:embed testdata/*.h264 testdata/*.rgba.gz
var testdata embed.FS

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := testdata.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func loadOrSkip(t *testing.T) {
	t.Helper()
	if err := Load(); err != nil {
		t.Skip("FFmpeg 不可用：", err)
	}
}

func TestDecodeRanges(t *testing.T) {
	loadOrSkip(t)
	for _, name := range []string{"tv", "pc"} {
		t.Run(name, func(t *testing.T) {
			units := SplitAccessUnits(readFile(t, name+".h264"))
			if len(units) != 5 {
				t.Fatalf("访问单元数 = %d，应为 5", len(units))
			}
			d, err := NewH264()
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			var last *image.RGBA
			frames := 0
			for _, u := range units {
				img, err := d.Decode(u)
				if err != nil {
					t.Fatal(err)
				}
				if img != nil {
					frames++
					last = img
				}
			}
			if frames != 5 {
				t.Fatalf("帧数 = %d，应为 5", frames)
			}
			if b := last.Bounds(); b.Dx() != 320 || b.Dy() != 240 {
				t.Fatalf("尺寸 = %v", b)
			}
			t.Logf("info = %+v", d.Info())
			zr, err := gzip.NewReader(bytes.NewReader(readFile(t, name+".last.rgba.gz")))
			if err != nil {
				t.Fatal(err)
			}
			ref, err := io.ReadAll(zr)
			if err != nil {
				t.Fatal(err)
			}
			maxDiff, mean := Diff(last.Pix, ref)
			t.Logf("最大差 %v，平均差 %.3f", maxDiff, mean)
			for c := 0; c < 3; c++ {
				if maxDiff[c] > 3 || mean > 1 {
					t.Errorf("通道 %d 差异过大：最大 %d，平均 %.3f", c, maxDiff[c], mean)
				}
			}
		})
	}
}

func TestCloseAndGarbage(t *testing.T) {
	loadOrSkip(t)
	d, err := NewH264()
	if err != nil {
		t.Fatal(err)
	}
	// 垃圾数据不崩溃，返回错误或 nil 均可。
	junk := bytes.Repeat([]byte{0, 0, 0, 1, 0x65, 0xff, 0x12, 0x34}, 50)
	if img, err := d.Decode(junk); img != nil {
		t.Errorf("垃圾数据不应解出图像（err=%v）", err)
	}
	if _, err := d.Decode([]byte{1, 2, 3, 4, 5}); err != nil {
		t.Log("垃圾字节错误：", err)
	}
	d.Close()
	d.Close()
	if _, err := d.Decode(readFile(t, "tv.h264")); err == nil {
		t.Error("Close 后 Decode 应返回错误")
	}
}
