package decode

import (
	"errors"
	"fmt"
	"math"
	"unsafe"
)

// AVCodecParameters 偏移（64 位），按 codec_par.h 的字段顺序推导（int/enum 4 字节，指针 8 字节并 8 字节对齐）：
//
//	codec_type(enum)=0, codec_id(enum)=4, codec_tag(u32)=8, [pad 4],
//	extradata(ptr)=16, extradata_size(int)=24, [pad 4],
//	coded_side_data(ptr)=32, nb_coded_side_data=40, format=44, bit_rate(i64)=48,
//	bits_per_coded_sample=56, bits_per_raw_sample=60, profile=64, level=68,
//	width=72, height=76, sample_aspect_ratio(2×int)=80, framerate=88,
//	field_order=96, color_range=100, color_primaries=104, color_trc=108,
//	color_space=112, chroma_location=116, video_delay=120, [pad 4],
//	ch_layout(AVChannelLayout，24 字节，8 对齐)=128..152, sample_rate=152
const (
	offParCodecType    = 0
	offParCodecID      = 4
	offParExtradata    = 16
	offParExtradataLen = 24
	offParSampleRate   = 152
)

// AVFrame 偏移（64 位），按 frame.h 推导，前 116 字节已由 h264.go 验证：
//
//	data[8]=0..64, linesize[8]=64..96, extended_data(ptr)=96, width=104, height=108,
//	nb_samples=112, format=116, pict_type=120, sample_aspect_ratio=124..132,
//	pts(i64)=136, pkt_dts=144, time_base=152..160, quality=160, [pad 4],
//	opaque(ptr)=168, repeat_pict=176, sample_rate=180, buf[8]=184..248,
//	extended_buf=248, nb_extended_buf=256, [pad 4], side_data=264, nb_side_data=272,
//	flags=276, color_range=280, color_primaries=284, color_trc=288, colorspace=292,
//	chroma_location=296, [pad 4], best_effort_timestamp=304, metadata=312,
//	decode_error_flags=320, [pad 4], hw_frames_ctx=328, opaque_ref=336,
//	crop_top/bottom/left/right(size_t)=344..376, private_ref=376,
//	ch_layout=384（AVChannelLayout：order=+0, nb_channels=+4, u=+8, opaque=+16，共 24 字节）
const (
	offFrameNbSamples = 112
	offFrameNbChans   = 388 // AVFrame.ch_layout.nb_channels
)

const (
	// AACSampleRate 和 AACChannels 由 AudioSpecificConfig 固定。
	AACSampleRate = 48000
	AACChannels   = 2

	maxAACUnit       = 8192
	avMediaTypeAudio = 1       // AVMEDIA_TYPE_AUDIO
	avCodecIDAAC     = 0x15002 // AV_CODEC_ID_AAC（codec_id.h：MP2=0x15000、MP3、AAC 依次递增）；若有误，avcodec_open2 会因 id 不匹配失败
	avSampleFmtFLTP  = 8       // samplefmt.h：NONE=-1, U8=0, S16, S32, FLT, DBL, U8P, S16P, S32P, FLTP=8
	inputPadding     = 64      // AV_INPUT_BUFFER_PADDING_SIZE
)

// aacELDConfig 是 Mac 音频的 AudioSpecificConfig：ER AAC ELD，48 kHz，立体声，480 采样/帧，无 SBR。
var aacELDConfig = [4]byte{0xF8, 0xE6, 0x50, 0x00}

// AACELD 是 Mac 高性能音频的 AAC-ELD 解码器。不是并发安全的。
type AACELD struct {
	ctx   unsafe.Pointer
	pkt   unsafe.Pointer
	frame unsafe.Pointer
}

// NewAACELD 创建解码器。
func NewAACELD() (*AACELD, error) {
	if err := Load(); err != nil {
		return nil, err
	}
	codec := avcodecFns.FindDecoderByName("aac")
	if codec == nil {
		return nil, errors.New("FFmpeg 中没有 aac 解码器")
	}
	d := &AACELD{}
	d.ctx = avcodecFns.AllocContext3(codec)
	d.pkt = avcodecFns.PacketAlloc()
	d.frame = avutilFns.FrameAlloc()
	par := avcodecFns.ParametersAlloc()
	if d.ctx == nil || d.pkt == nil || d.frame == nil || par == nil {
		d.Close()
		return nil, errors.New("FFmpeg 分配内存失败")
	}
	defer avcodecFns.ParametersFree(&par)
	extra := avutilFns.Mallocz(uintptr(len(aacELDConfig) + inputPadding))
	if extra == nil {
		d.Close()
		return nil, errors.New("FFmpeg 分配内存失败")
	}
	copy(unsafe.Slice((*byte)(extra), len(aacELDConfig)), aacELDConfig[:])
	// extradata 的所有权交给 par，avcodec_parameters_free 会释放。
	*(*int32)(unsafe.Add(par, offParCodecType)) = avMediaTypeAudio
	*(*int32)(unsafe.Add(par, offParCodecID)) = avCodecIDAAC
	*(*unsafe.Pointer)(unsafe.Add(par, offParExtradata)) = extra
	*(*int32)(unsafe.Add(par, offParExtradataLen)) = int32(len(aacELDConfig))
	*(*int32)(unsafe.Add(par, offParSampleRate)) = AACSampleRate
	if r := avcodecFns.ParametersToCtx(d.ctx, par); r < 0 {
		err := fmt.Errorf("设置 aac 解码参数失败：%s", errText(r))
		d.Close()
		return nil, err
	}
	if r := avcodecFns.Open2(d.ctx, codec, nil); r < 0 {
		err := fmt.Errorf("打开 aac 解码器失败：%s", errText(r))
		d.Close()
		return nil, err
	}
	return d, nil
}

// Decode 解一个访问单元，把交错的 int16 立体声 PCM 追加到 dst 并返回；解码器暂无输出时原样返回 dst。
func (d *AACELD) Decode(unit []byte, dst []int16) ([]int16, error) {
	if d.ctx == nil {
		return dst, errors.New("解码器已关闭")
	}
	if len(unit) == 0 || len(unit) > maxAACUnit {
		return dst, errors.New("音频单元为空或过大")
	}
	if r := avcodecFns.NewPacket(d.pkt, int32(len(unit))); r < 0 {
		return dst, fmt.Errorf("分配数据包失败：%s", errText(r))
	}
	data := *(*unsafe.Pointer)(unsafe.Add(d.pkt, offPacketData))
	copy(unsafe.Slice((*byte)(data), len(unit)), unit)
	defer avcodecFns.PacketUnref(d.pkt)
	r := avcodecFns.SendPacket(d.ctx, d.pkt)
	if r == errEAGAIN {
		var err error
		if dst, err = d.drain(dst); err != nil {
			return dst, err
		}
		r = avcodecFns.SendPacket(d.ctx, d.pkt)
		if r == errEAGAIN {
			return dst, errors.New("送入数据包失败：解码器重送后仍然繁忙")
		}
	}
	if r < 0 {
		return dst, fmt.Errorf("送入数据包失败：%s", errText(r))
	}
	return d.drain(dst)
}

// drain 取走解码器当前所有输出并追加到 dst。
func (d *AACELD) drain(dst []int16) ([]int16, error) {
	for {
		r := avcodecFns.ReceiveFrame(d.ctx, d.frame)
		if r == errEAGAIN || r == errEOF {
			return dst, nil
		}
		if r < 0 {
			return dst, fmt.Errorf("接收帧失败：%s", errText(r))
		}
		format := *(*int32)(unsafe.Add(d.frame, offFrameFormat))
		n := int(*(*int32)(unsafe.Add(d.frame, offFrameNbSamples)))
		ch := *(*int32)(unsafe.Add(d.frame, offFrameNbChans))
		if format != avSampleFmtFLTP {
			return dst, fmt.Errorf("音频采样格式 %d 不是 FLTP", format)
		}
		if ch != AACChannels {
			return dst, fmt.Errorf("声道数 %d，应为 %d", ch, AACChannels)
		}
		if n <= 0 || n > 1<<16 {
			return dst, fmt.Errorf("音频帧采样数异常：%d", n)
		}
		l := *(*unsafe.Pointer)(unsafe.Add(d.frame, offFrameData))
		rt := *(*unsafe.Pointer)(unsafe.Add(d.frame, offFrameData+8))
		if l == nil || rt == nil {
			return dst, errors.New("音频帧缺少声道数据")
		}
		dst = fltpToS16(dst, unsafe.Slice((*float32)(l), n), unsafe.Slice((*float32)(rt), n))
	}
}

// fltpToS16 把左右声道的浮点采样限幅到 [-1,1]，乘 32767 四舍五入，交错追加到 dst。
func fltpToS16(dst []int16, l, r []float32) []int16 {
	conv := func(v float32) int16 {
		f := float64(v)
		if f != f { // NaN
			return 0
		}
		f = math.Max(-1, math.Min(1, f))
		return int16(math.Round(f * 32767))
	}
	for i := range l {
		dst = append(dst, conv(l[i]), conv(r[i]))
	}
	return dst
}

// Close 释放所有 FFmpeg 资源，可重复调用。
func (d *AACELD) Close() {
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
