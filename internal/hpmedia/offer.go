// Package hpmedia 构造高性能模式的 0x1c 协商消息，并解析 Mac 在编码 1010 矩形里的回复。
//
// 本文件移植自 zDesk（https://github.com/andrewtheguy/zdesk）的
// src/vnc_apple_media.rs，提交 cc4ef5ea21d260957164be9f0ce83790fd3b357e，
// MIT 许可，见同目录 LICENSE-zdesk。
//
// 本包只处理纯数据：AVConference offer 的构造、0x1c 消息的布局、1010 回复的解析。
// 不涉及网络、UDP、SRTP。目前只支持一个显示器。
package hpmedia

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
)

// 0x1c 的 flags 位。
const (
	flag60FPS    = 0x1 // 查看端接收 60 帧每秒
	flagNoCursor = 0x4 // 采集时不把指针画进画面
	flags        = flag60FPS | flagNoCursor
)

// 协商器模式（avcMediaStreamNegotiatorMode）。
const (
	modeAudio = 8
	modeVideo = 7
)

// remoteEndpointInfo 是 macOS 26.6 (25G83) 上 Apple 客户端报告的机型和版本。
var remoteEndpointInfo = []byte{
	0x08, 0x00, // f1 = 0
	0x10, 0x01, // f2 = 1
	0x1a, 0x0d, 'V', 'i', 'r', 't', 'u', 'a', 'l', 'M', 'a', 'c', '2', ',', '1',
	0x22, 0x08, '2', '2', '1', '5', '.', '5', '.', '1',
	0x2a, 0x05, '2', '5', 'G', '8', '3',
}

// viceroy 是协商库的名称和版本，放在 blob 的 f6。
const viceroy = "Viceroy 1.7.0"

// blob 的 f13，两种模式不同，未进一步解码。
const (
	audioF13 uint64 = 17_169_649_764_059_066_368
	videoF13 uint64 = 17_169_649_764_516_085_760
)

// codecEntry 是 blob 里重复的 f9：音频编码和 f1=0 的码率（单位 bit/s）。
type codecEntry struct {
	f1, f2 uint64
	f3     uint64
	hasF3  bool
}

// codecEntries 是音频 offer 的顺序；视频 offer 把第 4 项挪到最前。
var codecEntries = []codecEntry{
	{1, 299, 0, false},
	{4074, 0, 16_384, true},
	{0, 75_000_000, 524_288, true},
	{0, 20_000_000, 98_304, true},
	{0, 40_000_000, 12_288, true},
	{0, 60_000_000, 262_144, true},
	{16, 4100, 0, false},
	{0, 100_000_000, 1_048_576, true},
	{4, 6500, 0, false},
	{0, 6_000_000, 131_072, true},
}

// strips 是 Apple 的 tilesPerFrame：HEVC 画面分成的条数。
const strips = 4

// StripRows 返回高度为 height 的显示器每条的行数：先取四分之一（整除），
// 再向上取到 16 的倍数。834 行时条会比最后几行短，这与 zDesk 一致。
func StripRows(height uint16) int {
	q := int(height) / strips
	return (q + 15) / 16 * 16
}

// Codec 决定 Mac 用哪种编码发画面。
type Codec int

const (
	// HEVC 同时给出 H.264（123）和 HEVC（100），Mac 回 HEVC。默认值。
	HEVC Codec = iota
	// H264 只给出 H.264（123）。
	H264
)

// proto 是最小的 protobuf 写入器。
type proto struct{ b []byte }

func (p *proto) varint(v uint64) {
	for v >= 0x80 {
		p.b = append(p.b, byte(v)|0x80)
		v >>= 7
	}
	p.b = append(p.b, byte(v))
}

func (p *proto) uint(field, v uint64) {
	p.varint(field << 3)
	p.varint(v)
}

func (p *proto) bytes(field uint64, v []byte) {
	p.varint(field<<3 | 2)
	p.varint(uint64(len(v)))
	p.b = append(p.b, v...)
}

func (p *proto) message(field uint64, inner *proto) { p.bytes(field, inner.b) }

func (e codecEntry) proto() *proto {
	p := &proto{}
	p.uint(1, e.f1)
	p.uint(2, e.f2)
	if e.hasF3 {
		p.uint(3, e.f3)
	}
	return p
}

// blobTail 写每个 blob 共有的结尾：库名、f8、编码列表、f13、f14=2、f16=0。
func blobTail(blob *proto, codecs []codecEntry, f13 uint64) {
	blob.bytes(6, []byte(viceroy))
	blob.uint(8, 0)
	for _, e := range codecs {
		blob.message(9, e.proto())
	}
	blob.uint(13, f13)
	blob.uint(14, 2)
	blob.uint(16, 0)
}

// audioOfferBlob 是压缩前的音频 offer：field 3 里一路音频，SSRC 为 ssrc。
func audioOfferBlob(ssrc uint32) []byte {
	blob := &proto{}
	blob.uint(1, 1)
	blob.uint(2, 1)
	stream := &proto{}
	stream.uint(1, uint64(ssrc))
	stream.uint(2, 0)
	stream.uint(3, 0)
	// 接收的 RTP 负载类型，每个一位；0x1000 是 AAC-ELD 的 101。Apple 查看端同样发 0x5E7F。
	stream.uint(4, 24_191)
	stream.uint(5, 0)
	stream.uint(6, 0)
	blob.message(3, stream)
	blobTail(blob, codecEntries, audioF13)
	return blob.b
}

func videoCodecLevel(which uint64) *proto {
	p := &proto{}
	p.uint(1, 1)
	p.uint(2, which)
	p.uint(3, 50_115)
	p.uint(4, 0)
	return p
}

func videoCodec(id uint64, levels []uint64, features string, f4 uint64) *proto {
	p := &proto{}
	p.uint(1, id)
	for _, l := range levels {
		p.message(2, videoCodecLevel(l))
	}
	p.bytes(3, []byte(features))
	p.uint(4, f4)
	return p
}

// videoOfferBlob 是压缩前的视频 offer：一路 width×height 的画面，每帧 tiles 幅图。
func videoOfferBlob(ssrc uint32, width, height uint16, tiles uint64, codec Codec) []byte {
	blob := &proto{}
	blob.uint(1, 1)
	blob.uint(2, 1)
	stream := &proto{}
	stream.uint(1, uint64(ssrc))
	stream.uint(2, 0)
	stream.message(3, videoCodec(123, []uint64{1, 2, 1, 2},
		"FLS;MS:-1;LF:-1;LTR;CABAC;POS:0;EOD:1;HTS:2;RR:3;AR:4/3,5/8;XR:4/3,5/8;", 1))
	if codec == HEVC {
		stream.message(3, videoCodec(100, []uint64{1, 2},
			"FLS;LF:-1;POS:5;EOD:1;HTS:2;RR:3;POSE:4;AR:4/3,5/8;XR:4/3,5/8;", 14))
	}
	stream.uint(4, uint64(width))
	stream.uint(5, uint64(height))
	stream.uint(6, tiles)
	stream.uint(7, 1)
	stream.uint(8, 63)
	stream.uint(9, 1)
	stream.uint(12, 1)
	blob.message(5, stream)
	// 同样的条目，把 {0, 40000000, 12288} 挪到最前。
	codecs := make([]codecEntry, 0, len(codecEntries))
	codecs = append(codecs, codecEntries[4])
	codecs = append(codecs, codecEntries[:4]...)
	codecs = append(codecs, codecEntries[5:]...)
	blobTail(blob, codecs, videoF13)
	return blob.b
}

// plist 字典里的值：只有 offer 用到的三种。
type plistValue struct {
	data []byte // 非 nil 时为 Data
	num  byte   // data 和 str 都为空时为 Int
	str  string
	kind int // 0 Data, 1 Int, 2 Str
}

type plistEntry struct {
	key string
	val plistValue
}

func plistMarker(out []byte, kind byte, count int) []byte {
	switch {
	case count < 15:
		return append(out, kind|byte(count))
	case count < 256:
		return append(out, kind|0x0f, 0x10, byte(count))
	default:
		return append(out, kind|0x0f, 0x11, byte(count>>8), byte(count))
	}
}

// bplistDict 生成只含一个字典的二进制 plist：对象表（字典、键、值）、偏移表、32 字节 trailer。
// 偏移用 2 字节，调用方要保证总长不超过 65535。
func bplistDict(entries []plistEntry) []byte {
	out := []byte("bplist00")
	offsets := make([]int, 0, 1+2*len(entries))
	n := len(entries)
	// 对象 0：字典，键引用 1..n，值引用 n+1..2n。
	offsets = append(offsets, len(out))
	out = plistMarker(out, 0xd0, n)
	for i := 0; i < n; i++ {
		out = append(out, byte(1+i))
	}
	for i := 0; i < n; i++ {
		out = append(out, byte(1+n+i))
	}
	for _, e := range entries {
		offsets = append(offsets, len(out))
		out = plistMarker(out, 0x50, len(e.key))
		out = append(out, e.key...)
	}
	for _, e := range entries {
		offsets = append(offsets, len(out))
		switch e.val.kind {
		case 0:
			out = plistMarker(out, 0x40, len(e.val.data))
			out = append(out, e.val.data...)
		case 1:
			out = append(out, 0x10, e.val.num)
		default:
			out = plistMarker(out, 0x50, len(e.val.str))
			out = append(out, e.val.str...)
		}
	}
	table := len(out)
	for _, o := range offsets {
		out = binary.BigEndian.AppendUint16(out, uint16(o))
	}
	// trailer：5 字节未用、排序版本、偏移整数宽度、对象引用宽度、对象数、顶层对象、偏移表位置。
	out = append(out, 0, 0, 0, 0, 0, 0, 2, 1)
	out = binary.BigEndian.AppendUint64(out, uint64(len(offsets)))
	out = binary.BigEndian.AppendUint64(out, 0)
	out = binary.BigEndian.AppendUint64(out, uint64(table))
	return out
}

// offer 生成一个 AVConference offer plist：协商模式、压缩后的 blob、查看端信息和 call id。
// 结果超过 u16 时返回错误。
func offer(mode byte, blob []byte, callID string) ([]byte, error) {
	var zb bytes.Buffer
	zw := zlib.NewWriter(&zb)
	if _, err := zw.Write(blob); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	out := bplistDict([]plistEntry{
		{"avcMediaStreamOptionRemoteEndpointInfo", plistValue{data: remoteEndpointInfo, kind: 0}},
		{"avcMediaStreamNegotiatorMode", plistValue{num: mode, kind: 1}},
		{"avcMediaStreamNegotiatorMediaBlob", plistValue{data: zb.Bytes(), kind: 0}},
		{"avcMediaStreamOptionCallID", plistValue{str: callID, kind: 2}},
	})
	if len(out) > 0xffff {
		return nil, fmt.Errorf("hpmedia: offer 长 %d 字节，超出 u16", len(out))
	}
	return out, nil
}
