// Package decode 用 FFmpeg 共享库把 H.264 访问单元解成 RGBA 图像。
//
// FFmpeg 为 LGPL v3+ 许可，本包以动态链接方式（运行时经 mygo ffi 加载）使用它，
// DLL 不随仓库分发。需要 BtbN 的 FFmpeg n8.1 lgpl-shared 构建中的
// avutil-60、swresample-6、swscale-9、avcodec-62，放在可执行文件所在目录。
package decode

import (
	"errors"
	"fmt"
	"image"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/egoist/mygo/ffi"
)

// 结构体偏移（64 位），来自 FFmpeg 8.1 的 libavcodec/packet.h 和 libavutil/frame.h。
// 这些字段位置长期稳定；测试会用解码结果的尺寸和格式间接验证。
const (
	offPacketData     = 24  // AVPacket.data
	offPacketSize     = 32  // AVPacket.size
	offFrameData      = 0   // AVFrame.data[8]
	offFrameLinesize  = 64  // AVFrame.linesize[8]
	offFrameWidth     = 104 // AVFrame.width
	offFrameHeight    = 108 // AVFrame.height
	offFrameFormat    = 116 // AVFrame.format
	errEAGAIN         = -11 // AVERROR(EAGAIN)，Windows 上 EAGAIN=11
	errEOF            = -0x20464F45
	swsFlags          = 2 | 0x40000 | 0x2000 // SWS_BILINEAR|SWS_ACCURATE_RND|SWS_FULL_CHR_H_INT
	swsCSITU709       = 1
	swsCSITU601       = 5
	avColRangeJPEG    = 2
	avColSpcBT709     = 1
	avColSpcBT470BG   = 5
	avColSpcSMPTE170M = 6
)

const (
	wantAvutil   = 60
	wantSwscale  = 9
	wantAvcodec  = 62
	dllHint      = "avutil-60.dll、swresample-6.dll、swscale-9.dll、avcodec-62.dll（FFmpeg n8.1 lgpl-shared）"
	maxInputSize = 1 << 30
)

var (
	libAvutil     = ffi.New("avutil-60", nil)
	libSwresample = ffi.New("swresample-6", nil)
	libSwscale    = ffi.New("swscale-9", nil)
	libAvcodec    = ffi.New("avcodec-62", nil)
)

// 各库的函数。句柄类型统一用 unsafe.Pointer。
var (
	avutilFns struct {
		AvutilVersion func() uint32                                                        `ffi:"avutil_version"`
		OptSet        func(obj unsafe.Pointer, name, val string, flags int32) int32        `ffi:"av_opt_set"`
		OptGetInt     func(obj unsafe.Pointer, name string, flags int32, out *int64) int32 `ffi:"av_opt_get_int"`
		GetPixFmtName func(fmt int32) string                                               `ffi:"av_get_pix_fmt_name"`
		GetPixFmt     func(name string) int32                                              `ffi:"av_get_pix_fmt"`
		Strerror      func(code int32, buf unsafe.Pointer, size uintptr) int32             `ffi:"av_strerror"`
		FrameAlloc    func() unsafe.Pointer                                                `ffi:"av_frame_alloc"`
		FrameFree     func(frame *unsafe.Pointer)                                          `ffi:"av_frame_free"`
		Mallocz       func(size uintptr) unsafe.Pointer                                    `ffi:"av_mallocz"`
	}
	swscaleFns struct {
		SwscaleVersion       func() uint32                                                                                                             `ffi:"swscale_version"`
		GetCachedContext     func(ctx unsafe.Pointer, sw, sh, sfmt, dw, dh, dfmt, flags int32, sf, df, param unsafe.Pointer) unsafe.Pointer            `ffi:"sws_getCachedContext"`
		GetCoefficients      func(cs int32) unsafe.Pointer                                                                                             `ffi:"sws_getCoefficients"`
		SetColorspaceDetails func(ctx, inv unsafe.Pointer, srcRange int32, tbl unsafe.Pointer, dstRange, brightness, contrast, saturation int32) int32 `ffi:"sws_setColorspaceDetails"`
		Scale                func(ctx, src, srcStride unsafe.Pointer, y, h int32, dst, dstStride unsafe.Pointer) int32                                 `ffi:"sws_scale"`
		FreeContext          func(ctx unsafe.Pointer)                                                                                                  `ffi:"sws_freeContext"`
	}
	avcodecFns struct {
		AvcodecVersion    func() uint32                               `ffi:"avcodec_version"`
		FindDecoderByName func(name string) unsafe.Pointer            `ffi:"avcodec_find_decoder_by_name"`
		AllocContext3     func(codec unsafe.Pointer) unsafe.Pointer   `ffi:"avcodec_alloc_context3"`
		Open2             func(ctx, codec, opts unsafe.Pointer) int32 `ffi:"avcodec_open2"`
		FreeContext       func(ctx *unsafe.Pointer)                   `ffi:"avcodec_free_context"`
		PacketAlloc       func() unsafe.Pointer                       `ffi:"av_packet_alloc"`
		PacketFree        func(pkt *unsafe.Pointer)                   `ffi:"av_packet_free"`
		PacketUnref       func(pkt unsafe.Pointer)                    `ffi:"av_packet_unref"`
		NewPacket         func(pkt unsafe.Pointer, size int32) int32  `ffi:"av_new_packet"`
		SendPacket        func(ctx, pkt unsafe.Pointer) int32         `ffi:"avcodec_send_packet"`
		ReceiveFrame      func(ctx, frame unsafe.Pointer) int32       `ffi:"avcodec_receive_frame"`
		ParametersAlloc   func() unsafe.Pointer                       `ffi:"avcodec_parameters_alloc"`
		ParametersFree    func(par *unsafe.Pointer)                   `ffi:"avcodec_parameters_free"`
		ParametersToCtx   func(ctx, par unsafe.Pointer) int32         `ffi:"avcodec_parameters_to_context"`
	}
)

var (
	loadOnce sync.Once
	loadErr  error
)

// Load 加载 FFmpeg 共享库并检查主版本（avutil 60、swscale 9、avcodec 62），只做一次。
func Load() error {
	loadOnce.Do(func() { loadErr = load() })
	return loadErr
}

func load() error {
	fail := func(err error) error {
		return fmt.Errorf("无法加载 FFmpeg 共享库，需要 %s：%w", dllHint, err)
	}
	// 按依赖顺序加载，让 Windows 解析依赖时复用已加载的模块。
	if err := libAvutil.Bind(&avutilFns); err != nil {
		return fail(err)
	}
	if v := avutilFns.AvutilVersion() >> 16; v != wantAvutil {
		return fmt.Errorf("avutil 主版本为 %d，需要 %d，请使用 %s", v, wantAvutil, dllHint)
	}
	if err := libSwresample.Load(); err != nil {
		return fail(err)
	}
	if err := libSwscale.Bind(&swscaleFns); err != nil {
		return fail(err)
	}
	if v := swscaleFns.SwscaleVersion() >> 16; v != wantSwscale {
		return fmt.Errorf("swscale 主版本为 %d，需要 %d，请使用 %s", v, wantSwscale, dllHint)
	}
	if err := libAvcodec.Bind(&avcodecFns); err != nil {
		return fail(err)
	}
	if v := avcodecFns.AvcodecVersion() >> 16; v != wantAvcodec {
		return fmt.Errorf("avcodec 主版本为 %d，需要 %d，请使用 %s", v, wantAvcodec, dllHint)
	}
	return nil
}

// FrameInfo 是最近一帧的解码器报告。
type FrameInfo struct {
	PixFmt     string // 像素格式名，如 yuvj420p
	ColorRange int    // AVCOL_RANGE：0 未指定，1 有限，2 全范围
	Colorspace int    // AVCOL_SPC：1 bt709，5 bt470bg，6 smpte170m 等
}

// H264 是一个 H.264 解码器加 RGBA 转换。不是并发安全的。
type H264 struct {
	ctx   unsafe.Pointer
	pkt   unsafe.Pointer
	frame unsafe.Pointer
	sws   unsafe.Pointer
	info  FrameInfo
}

// NewH264 创建解码器。
func NewH264() (*H264, error) {
	if err := Load(); err != nil {
		return nil, err
	}
	codec := avcodecFns.FindDecoderByName("h264")
	if codec == nil {
		return nil, errors.New("FFmpeg 中没有 h264 解码器")
	}
	d := &H264{}
	d.ctx = avcodecFns.AllocContext3(codec)
	d.pkt = avcodecFns.PacketAlloc()
	d.frame = avutilFns.FrameAlloc()
	if d.ctx == nil || d.pkt == nil || d.frame == nil {
		d.Close()
		return nil, errors.New("FFmpeg 分配内存失败")
	}
	// 帧级多线程会增加延迟，只用 slice 线程。
	for _, kv := range [][2]string{{"threads", "0"}, {"thread_type", "slice"}, {"flags", "+low_delay"}} {
		if r := avutilFns.OptSet(d.ctx, kv[0], kv[1], 0); r < 0 {
			err := fmt.Errorf("设置解码器选项 %s 失败：%s", kv[0], errText(r))
			d.Close()
			return nil, err
		}
	}
	if r := avcodecFns.Open2(d.ctx, codec, nil); r < 0 {
		err := fmt.Errorf("打开 h264 解码器失败：%s", errText(r))
		d.Close()
		return nil, err
	}
	return d, nil
}

// Info 返回最近一次解出的帧的像素格式、范围和色彩空间。
func (d *H264) Info() FrameInfo { return d.info }

// Decode 送入一个完整访问单元（Annex B，带起始码），返回解出的图像；解码器暂时没输出时返回 nil, nil。
// 返回的图像归调用方所有。
func (d *H264) Decode(annexB []byte) (*image.RGBA, error) {
	if d.ctx == nil {
		return nil, errors.New("解码器已关闭")
	}
	if len(annexB) == 0 || len(annexB) > maxInputSize {
		return nil, errors.New("访问单元为空或过大")
	}
	if r := avcodecFns.NewPacket(d.pkt, int32(len(annexB))); r < 0 {
		return nil, fmt.Errorf("分配数据包失败：%s", errText(r))
	}
	// av_new_packet 分配了 data；这里是 C 内存，直接拷入。
	data := *(*unsafe.Pointer)(unsafe.Add(d.pkt, offPacketData))
	copy(unsafe.Slice((*byte)(data), len(annexB)), annexB)
	// 无论怎样都要在返回前释放包内部缓冲，保留包结构复用。
	defer avcodecFns.PacketUnref(d.pkt)
	var out *image.RGBA
	r := avcodecFns.SendPacket(d.ctx, d.pkt)
	if r == errEAGAIN {
		// 解码器输出已满，这个包没有被接受：先取走输出，再把同一个包重送一次。
		var err error
		if out, err = d.drain(nil); err != nil {
			return out, err
		}
		r = avcodecFns.SendPacket(d.ctx, d.pkt)
		if r == errEAGAIN {
			return out, errors.New("送入数据包失败：解码器重送后仍然繁忙")
		}
	}
	if r < 0 {
		return out, fmt.Errorf("送入数据包失败：%s", errText(r))
	}
	return d.drain(out)
}

// drain 取走解码器当前所有输出，返回最后一张图；out 是之前已取到的图。
func (d *H264) drain(out *image.RGBA) (*image.RGBA, error) {
	for {
		r := avcodecFns.ReceiveFrame(d.ctx, d.frame)
		if r == errEAGAIN || r == errEOF {
			return out, nil
		}
		if r < 0 {
			return out, fmt.Errorf("接收帧失败：%s", errText(r))
		}
		img, err := d.convert()
		if err != nil {
			return out, err
		}
		out = img
	}
}

// convert 把 d.frame 转成新分配的 RGBA 图像。
func (d *H264) convert() (*image.RGBA, error) {
	w := int(*(*int32)(unsafe.Add(d.frame, offFrameWidth)))
	h := int(*(*int32)(unsafe.Add(d.frame, offFrameHeight)))
	format := *(*int32)(unsafe.Add(d.frame, offFrameFormat))
	if w <= 0 || h <= 0 || w > 1<<15 || h > 1<<15 {
		return nil, fmt.Errorf("帧尺寸异常：%dx%d", w, h)
	}
	name := avutilFns.GetPixFmtName(format)

	var rng, spc int64
	if avutilFns.OptGetInt(d.ctx, "color_range", 0, &rng) < 0 {
		rng = 0
	}
	if avutilFns.OptGetInt(d.ctx, "colorspace", 0, &spc) < 0 {
		spc = 0
	}
	d.info = FrameInfo{PixFmt: name, ColorRange: int(rng), Colorspace: int(spc)}
	fullRange := rng == avColRangeJPEG || strings.HasPrefix(name, "yuvj")
	coef := int32(swsCSITU709)
	switch spc {
	case avColSpcBT470BG, avColSpcSMPTE170M:
		coef = swsCSITU601
	}

	rgba := avutilFns.GetPixFmt("rgba")
	if rgba < 0 {
		return nil, errors.New("FFmpeg 不认识 rgba 像素格式")
	}
	d.sws = swscaleFns.GetCachedContext(d.sws, int32(w), int32(h), format, int32(w), int32(h), rgba, swsFlags, nil, nil, nil)
	if d.sws == nil {
		return nil, fmt.Errorf("创建 swscale 上下文失败（像素格式 %s）", name)
	}
	table := swscaleFns.GetCoefficients(coef)
	srcRange := int32(0)
	if fullRange {
		srcRange = 1
	}
	if r := swscaleFns.SetColorspaceDetails(d.sws, table, srcRange, table, 1, 0, 1<<16, 1<<16); r < 0 {
		return nil, errors.New("sws_setColorspaceDetails 失败（像素格式不支持设置色彩空间）")
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var src [4]unsafe.Pointer
	var srcStride [4]int32
	for i := range src {
		src[i] = *(*unsafe.Pointer)(unsafe.Add(d.frame, offFrameData+i*8))
		srcStride[i] = *(*int32)(unsafe.Add(d.frame, offFrameLinesize+i*4))
	}
	dst := [4]unsafe.Pointer{unsafe.Pointer(&img.Pix[0])}
	dstStride := [4]int32{int32(img.Stride)}

	// 指向 Go 内存的指针传给 C 前钉住，调用结束解除；C 不保留它们。
	var pin runtime.Pinner
	pin.Pin(&img.Pix[0])
	pin.Pin(&src[0])
	pin.Pin(&srcStride[0])
	pin.Pin(&dst[0])
	pin.Pin(&dstStride[0])
	n := swscaleFns.Scale(d.sws, unsafe.Pointer(&src[0]), unsafe.Pointer(&srcStride[0]), 0, int32(h), unsafe.Pointer(&dst[0]), unsafe.Pointer(&dstStride[0]))
	pin.Unpin()
	if int(n) != h {
		return nil, fmt.Errorf("sws_scale 只转换了 %d 行，应为 %d", n, h)
	}
	return img, nil
}

// Close 释放所有 FFmpeg 资源，可重复调用。
func (d *H264) Close() {
	if d.sws != nil {
		swscaleFns.FreeContext(d.sws)
		d.sws = nil
	}
	if d.frame != nil {
		avutilFns.FrameFree(&d.frame)
	}
	if d.pkt != nil {
		avcodecFns.PacketFree(&d.pkt)
	}
	if d.ctx != nil {
		avcodecFns.FreeContext(&d.ctx)
	}
}

// errText 把 FFmpeg 错误码转成文本。
func errText(code int32) string {
	buf := make([]byte, 128)
	var pin runtime.Pinner
	pin.Pin(&buf[0])
	r := avutilFns.Strerror(code, unsafe.Pointer(&buf[0]), uintptr(len(buf)))
	pin.Unpin()
	if r < 0 {
		return fmt.Sprintf("错误码 %d", code)
	}
	n := 0
	for n < len(buf) && buf[n] != 0 {
		n++
	}
	return string(buf[:n])
}
