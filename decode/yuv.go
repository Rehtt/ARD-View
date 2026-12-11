package decode

import (
	"image"
	"strings"
)

// VideoFrame 的两种输出互斥；零值表示解码器还没有输出。
type VideoFrame struct {
	YUV  *YUVFrame
	RGBA *image.RGBA
}

type YUVFormat uint8

const (
	NV12 YUVFormat = iota
	I420
)

type YUVMatrix uint8

const (
	BT601 YUVMatrix = iota
	BT709
)

// YUVFrame 保存 Go 自有的平面，可在显示方释放该帧后用于下一次解码。
type YUVFrame struct {
	Width, Height int
	Format        YUVFormat
	Planes        [3][]byte
	Strides       [3]int
	Matrix        YUVMatrix
	FullRange     bool
}

func (info FrameInfo) matrix() YUVMatrix {
	if info.Colorspace == avColSpcBT470BG || info.Colorspace == avColSpcSMPTE170M {
		return BT601
	}
	return BT709
}

func (info FrameInfo) fullRange() bool {
	return info.ColorRange == avColRangeJPEG || strings.HasPrefix(info.PixFmt, "yuvj")
}

func (info FrameInfo) planeSizes(width, height int) (YUVFormat, [3]image.Point) {
	luma := image.Pt(width, height)
	chroma := image.Pt((width+1)/2, (height+1)/2)
	switch info.PixFmt {
	case "nv12":
		chroma.X *= 2
		return NV12, [3]image.Point{luma, chroma}
	case "yuv420p", "yuvj420p":
		return I420, [3]image.Point{luma, chroma, chroma}
	default:
		return 0, [3]image.Point{}
	}
}

func (dst *YUVFrame) copyPlanes(width, height int, info FrameInfo, src [3][]byte, strides [3]int) bool {
	if width <= 0 || height <= 0 || width > 1<<15 || height > 1<<15 {
		return false
	}
	format, dimensions := info.planeSizes(width, height)
	if dimensions[0].X == 0 || (format == NV12 && strides[1]%2 != 0) {
		return false
	}
	var sizes [3]int
	for plane, size := range dimensions {
		if size.X == 0 {
			continue
		}
		stride := strides[plane]
		if stride < size.X || len(src[plane]) < size.X || (len(src[plane])-size.X)/stride < size.Y-1 {
			return false
		}
		sizes[plane] = (size.Y-1)*stride + size.X
	}
	for plane, size := range sizes {
		if cap(dst.Planes[plane]) < size {
			dst.Planes[plane] = make([]byte, size)
		}
		dst.Planes[plane] = dst.Planes[plane][:size]
		copy(dst.Planes[plane], src[plane])
	}
	dst.Width, dst.Height, dst.Format = width, height, format
	dst.Strides, dst.Matrix, dst.FullRange = strides, info.matrix(), info.fullRange()
	return true
}
