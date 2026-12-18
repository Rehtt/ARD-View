package decode

import (
	"image"
	"strings"
	"testing"
)

// HEVC 测试码流来自 zDesk（MIT）的 tests/fixtures，8-bit 4:4:4 Range Extensions，见 testdata/README.md。
var hevcFixtures = []struct {
	name string
	w, h int
}{
	{"hevc-444-64x48.h265", 64, 48},
	{"wlshare-hevc-444-321x181.h265", 321, 181},
}

func TestDecodeHEVC(t *testing.T) { testDecodeHEVC(t, false) }

// TestDecodeHEVCHW 创建带 D3D11VA 的解码器。4:4:4 在多数 GPU 上没有硬解，回落软解也算通过。
func TestDecodeHEVCHW(t *testing.T) { testDecodeHEVC(t, true) }

func testDecodeHEVC(t *testing.T, hw bool) {
	loadOrSkip(t)
	for _, f := range hevcFixtures {
		t.Run(f.name, func(t *testing.T) {
			newDec := NewHEVC
			if hw {
				newDec = NewHEVCHW
			}
			d, err := newDec()
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if e := d.HWError(); hw && e != "" {
				t.Skip("硬解不可用：", e)
			}
			var last *image.RGBA
			frames := 0
			for _, u := range SplitHEVCAccessUnits(readFile(t, f.name)) {
				img, err := d.Decode(u)
				if err != nil {
					t.Fatal(err)
				}
				if img != nil {
					frames++
					last = img
					if b := img.Bounds(); b.Dx() != f.w || b.Dy() != f.h {
						t.Fatalf("第 %d 帧尺寸 = %v，应为 %dx%d", frames, b, f.w, f.h)
					}
				}
			}
			if frames == 0 {
				t.Fatal("没有解出任何帧")
			}
			info := d.Info()
			t.Logf("帧数 %d，info = %+v", frames, info)
			if !hw && info.HW {
				t.Error("软解不应报告硬解")
			}
			if !info.HW && !strings.Contains(info.PixFmt, "444") {
				t.Errorf("软解像素格式 = %s，应为 4:4:4", info.PixFmt)
			}
			checkNotFlat(t, last)
		})
	}
}

// checkNotFlat 要求图像不是全黑，也不是单一颜色。
func checkNotFlat(t *testing.T, img *image.RGBA) {
	t.Helper()
	first := [3]byte{img.Pix[0], img.Pix[1], img.Pix[2]}
	black, same := true, true
	for i := 0; i+3 < len(img.Pix); i += 4 {
		px := [3]byte{img.Pix[i], img.Pix[i+1], img.Pix[i+2]}
		if px != [3]byte{} {
			black = false
		}
		if px != first {
			same = false
		}
		if img.Pix[i+3] != 0xff {
			t.Fatalf("像素 %d 的 alpha = %d，应为 255", i/4, img.Pix[i+3])
		}
	}
	if black || same {
		t.Errorf("图像为单一颜色（全黑 %t，首像素 %v）", black, first)
	}
}

func TestCloseHEVC(t *testing.T) {
	loadOrSkip(t)
	d, err := NewHEVC()
	if err != nil {
		t.Fatal(err)
	}
	d.Close()
	d.Close()
	if _, err := d.Decode(SplitHEVCAccessUnits(readFile(t, hevcFixtures[0].name))[0]); err == nil {
		t.Error("Close 后 Decode 应返回错误")
	}
}

// 4:4:4 不走 YUV 直通：即使传入 dst，也应返回完整的 RGBA，dst 不被改动。
func TestDecodeYUVHEVC444(t *testing.T) {
	loadOrSkip(t)
	d, err := NewHEVC()
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var dst YUVFrame
	frames := 0
	for _, u := range SplitHEVCAccessUnits(readFile(t, hevcFixtures[1].name)) {
		out, err := d.DecodeYUV(u, &dst)
		if err != nil {
			t.Fatal(err)
		}
		if out.RGBA == nil {
			continue
		}
		frames++
		if out.YUV != nil || dst.Width != 0 || len(dst.Planes[0]) != 0 {
			t.Fatal("4:4:4 不应输出 YUV 帧")
		}
		if b := out.RGBA.Bounds(); b.Dx() != 321 || b.Dy() != 181 {
			t.Fatalf("尺寸 = %v", b)
		}
	}
	if frames == 0 {
		t.Fatal("没有解出任何帧")
	}
}

// 4:4:4 的范围和矩阵判断与 4:2:0 相同：yuvj444p 视为全范围，yuv444p 看解码器报告的 color_range。
func TestFrameInfo444(t *testing.T) {
	for _, test := range []struct {
		info   FrameInfo
		full   bool
		matrix YUVMatrix
	}{
		{FrameInfo{PixFmt: "yuvj444p", ColorRange: 2, Colorspace: 1}, true, BT709},
		{FrameInfo{PixFmt: "yuvj444p"}, true, BT709},
		{FrameInfo{PixFmt: "yuv444p", ColorRange: 2, Colorspace: 1}, true, BT709},
		{FrameInfo{PixFmt: "yuv444p", ColorRange: 1, Colorspace: 6}, false, BT601},
	} {
		if test.info.fullRange() != test.full || test.info.matrix() != test.matrix {
			t.Errorf("%+v：fullRange=%t matrix=%d", test.info, test.info.fullRange(), test.info.matrix())
		}
		if _, dims := test.info.planeSizes(64, 48); dims != [3]image.Point{} {
			t.Errorf("%s 不应走 YUV 直通", test.info.PixFmt)
		}
	}
}
