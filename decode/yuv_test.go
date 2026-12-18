package decode

import (
	"bytes"
	"image"
	"testing"
	"unsafe"
)

func TestYUVPlanes(t *testing.T) {
	for _, test := range []struct {
		info   FrameInfo
		format YUVFormat
		matrix YUVMatrix
		full   bool
	}{
		{FrameInfo{PixFmt: "nv12", Colorspace: 5}, NV12, BT601, false},
		{FrameInfo{PixFmt: "yuv420p", Colorspace: 6, ColorRange: 2}, I420, BT601, true},
		{FrameInfo{PixFmt: "yuvj420p", Colorspace: 1}, I420, BT709, true},
		{FrameInfo{PixFmt: "nv12", Colorspace: 9, ColorRange: 1}, NV12, BT709, false},
	} {
		t.Run(test.info.PixFmt, func(t *testing.T) {
			strides := [3]int{7, 5, 3}
			sizes := [3]int{19, 8, 6}
			if test.format == NV12 {
				strides, sizes = [3]int{7, 8}, [3]int{19, 14}
			}
			var dst YUVFrame
			var src [3][]byte
			for i, size := range sizes {
				src[i] = bytes.Repeat([]byte{byte(10 + i)}, size)
			}
			if !dst.copyPlanes(5, 3, test.info, src, strides) || dst.Width != 5 || dst.Height != 3 || dst.Strides != strides || dst.Format != test.format || dst.Matrix != test.matrix || dst.FullRange != test.full {
				t.Fatalf("帧格式或颜色报告错误：%+v", dst)
			}
			for i := range src {
				if !bytes.Equal(dst.Planes[i], src[i]) {
					t.Fatalf("平面 %d 与源数据不同", i)
				}
				clear(src[i])
				if sizes[i] > 0 && dst.Planes[i][0] == 0 {
					t.Fatalf("平面 %d 引用了源数据", i)
				}
			}
			first := &dst.Planes[0][0]
			if !dst.copyPlanes(5, 3, test.info, src, strides) || &dst.Planes[0][0] != first || dst.Planes[0][0] != 0 {
				t.Fatal("相同尺寸未复用目标缓冲或未写入新像素")
			}
		})
	}
}

func TestYUVRejectsInvalidPlanes(t *testing.T) {
	var dst YUVFrame
	for _, test := range []struct {
		name, format string
		stride, size int
	}{
		{"奇数色度步长", "nv12", 7, 13},
		{"负步长", "nv12", -6, 12},
		{"步长不足", "nv12", 4, 12},
		{"末行不足", "nv12", 6, 11},
		{"缺第三平面", "yuv420p", 3, 6},
		{"不支持的格式", "yuv444p", 6, 12},
	} {
		t.Run(test.name, func(t *testing.T) {
			src := [3][]byte{make([]byte, 15), make([]byte, test.size)}
			if dst.copyPlanes(5, 3, FrameInfo{PixFmt: test.format}, src, [3]int{5, test.stride, 3}) {
				t.Fatal("不应将此布局交给 YUV 位图")
			}
		})
	}
}

func TestDecodeYUV(t *testing.T)   { testDecodeYUV(t, false) }
func TestDecodeYUVHW(t *testing.T) { testDecodeYUV(t, true) }

func testDecodeYUV(t *testing.T, hw bool) {
	loadOrSkip(t)
	for _, name := range []string{"tv", "pc"} {
		t.Run(name, func(t *testing.T) {
			d, err := newVideo("h264", hw)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			if hw && d.HWError() != "" {
				t.Skip(d.HWError())
			}
			var dst YUVFrame
			frames := 0
			for _, unit := range SplitAccessUnits(readFile(t, name+".h264")) {
				out, err := d.DecodeYUV(unit, &dst)
				if err != nil {
					t.Fatal(err)
				}
				if out.YUV == nil || out.RGBA != nil || d.sws != nil {
					t.Fatal("未直接输出 YUV 帧")
				}
				if hw && !d.Info().HW {
					t.Skip("驱动未对这条流启用硬解")
				}
				if out.YUV != &dst || dst.Width != 320 || dst.Height != 240 || dst.Matrix != BT709 || dst.FullRange != (name == "pc") {
					t.Fatalf("尺寸 %dx%d，颜色矩阵 %d，全范围 %t", dst.Width, dst.Height, dst.Matrix, dst.FullRange)
				}
				widths := []int{320, 160, 160}
				if hw {
					widths = []int{320, 320}
				}
				if (hw && (dst.Format != NV12 || d.Info().PixFmt != "nv12" || len(dst.Planes[2]) != 0)) || (!hw && dst.Format != I420) {
					t.Fatalf("YUV 格式 %d，源格式 %s", dst.Format, d.Info().PixFmt)
				}
				for i, width := range widths {
					height := 120
					if i == 0 {
						height = 240
					}
					if dst.Strides[i] < width || len(dst.Planes[i]) < (height-1)*dst.Strides[i]+width {
						t.Fatalf("平面 %d 长度 %d，stride %d", i, len(dst.Planes[i]), dst.Strides[i])
					}
				}
				frames++
			}
			if frames != 5 {
				t.Fatalf("帧数 %d，应为 5", frames)
			}
		})
	}
}

func TestNV12FallsBackToRGBA(t *testing.T) {
	loadOrSkip(t)
	d, err := NewH264()
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	var alloc struct {
		FrameGetBuffer func(unsafe.Pointer, int32) int32 `ffi:"av_frame_get_buffer"`
	}
	if err := libAvutil.Bind(&alloc); err != nil {
		t.Fatal(err)
	}
	*(*int32)(unsafe.Add(d.frame, offFrameFormat)) = avutilFns.GetPixFmt("nv12")
	*(*int32)(unsafe.Add(d.frame, offFrameWidth)) = 32
	*(*int32)(unsafe.Add(d.frame, offFrameHeight)) = 16
	if rc := alloc.FrameGetBuffer(d.frame, 64); rc < 0 {
		t.Fatal(errText(rc))
	}
	check := func(t *testing.T) {
		t.Helper()
		out, err := d.convert(&YUVFrame{})
		if err != nil || out.YUV != nil || out.RGBA == nil || out.RGBA.Bounds().Size() != image.Pt(32, 16) {
			t.Fatalf("未回落 RGBA：err=%v", err)
		}
	}
	t.Run("odd_stride", func(t *testing.T) {
		stride := (*int32)(unsafe.Add(d.frame, offFrameLinesize+4))
		original := *stride
		defer func() { *stride = original }()
		*stride = 63
		check(t)
	})
	t.Run("short_plane", func(t *testing.T) {
		ref := avutilFns.FramePlaneBuffer(d.frame, 1)
		base := *(*unsafe.Pointer)(unsafe.Add(ref, 8))
		chroma := *(*unsafe.Pointer)(unsafe.Add(d.frame, offFrameData+8))
		size := (*uintptr)(unsafe.Add(ref, 16))
		original := *size
		defer func() { *size = original }()
		*size = uintptr(chroma) - uintptr(base) + 1
		check(t)
	})
}
