// 本文件的 HEVC 拆包（RFC 7798，单 tile、无 DONL/DOND）和 SPS 读取移植自 zDesk
// （https://github.com/andrewtheguy/zdesk）的 vnc_apple_media.rs 与 hevc.rs，MIT 许可，
// 见同目录 LICENSE-zdesk。只移植单 tile 的 HEVC，不含条带、DON 和 refresh。

package hpmedia

import "fmt"

// HEVC 的 NAL 类型（NAL 头第一字节 >> 1 & 0x3f）。
const (
	hevcIRAPFirst = 16 // BLA_W_LP
	hevcIRAPLast  = 23 // 保留的 IRAP
	hevcVPS       = 32
	hevcSPS       = 33
	hevcPPS       = 34
	hevcAP        = 48 // 聚合包
	hevcFU        = 49 // 分片包
)

// hevcNALType 取 NAL 头第一字节里的类型。
func hevcNALType(first byte) byte { return first >> 1 & 0x3f }

// HEVCDepacketizer 把单 tile HEVC 的 RTP 负载拼成访问单元，接口和语义同 H264Depacketizer。
// 不是并发安全的。
//
// 一帧在 marker 包结束，或时间戳变化时结束；序号缺口使所在帧作废。
// 丢包后丢弃一切，直到含 IRAP 切片或参数集的完整帧（不认 refresh）。
type HEVCDepacketizer struct {
	ssrc    uint32
	hasSSRC bool

	nextSeq uint16
	hasSeq  bool
	ts      uint32
	hasTS   bool

	unit     AccessUnit
	fragment []byte // 正在拼的 FU；非 nil 表示有未结束的分片
	damaged  bool
	synced   bool
}

// NewHEVCDepacketizer 返回一个新的拆包器。
func NewHEVCDepacketizer() *HEVCDepacketizer { return &HEVCDepacketizer{} }

// Push 处理一个已认证的包。返回值三选一：nil, false（还没完整的一帧）；
// unit, false（完整且可解码的一帧）；nil, true（丢包，应向 Mac 请求关键帧）。
func (d *HEVCDepacketizer) Push(h RTPHeader, payload []byte) (AccessUnit, bool) {
	if !d.hasSSRC || d.ssrc != h.SSRC {
		*d = HEVCDepacketizer{ssrc: h.SSRC, hasSSRC: true}
	}
	lost := false
	if d.hasSeq {
		ahead := h.Sequence - d.nextSeq
		if ahead >= 0x8000 {
			return nil, false // 重复或迟到的包
		}
		lost = ahead != 0
	}
	d.nextSeq, d.hasSeq = h.Sequence+1, true
	if d.hasTS && d.ts != h.Timestamp && (d.damaged || len(d.unit) > 0 || d.fragment != nil) {
		// 上一帧的 marker 包没来。
		d.damaged = true
		d.finish()
	}
	d.damaged = d.damaged || lost
	d.ts, d.hasTS = h.Timestamp, true
	d.parse(payload)

	needKey := false
	if lost {
		d.synced = false
		needKey = true
	}
	if h.Marker {
		if unit := d.finish(); unit != nil && d.judge(unit) {
			return unit, false
		}
		if !d.synced {
			needKey = true
		}
	}
	return nil, needKey
}

// judge 在未同步时检查这一帧能否作为同步点，返回这一帧是否可交出。
func (d *HEVCDepacketizer) judge(unit AccessUnit) bool {
	if !d.synced {
		for _, nal := range unit {
			if t := hevcNALType(nal[0]); t >= hevcIRAPFirst && t <= hevcIRAPLast || t >= hevcVPS && t <= hevcPPS {
				d.synced = true
				break
			}
		}
	}
	return d.synced
}

// finish 结束当前帧：完整则返回，否则返回 nil。
func (d *HEVCDepacketizer) finish() AccessUnit {
	unit := d.unit
	damaged := d.damaged || d.fragment != nil
	d.unit, d.damaged, d.fragment = nil, false, nil
	if damaged || len(unit) == 0 {
		return nil
	}
	return unit
}

func (d *HEVCDepacketizer) parse(payload []byte) {
	if len(payload) < 2 { // NAL 头 2 字节
		d.damaged = true
		return
	}
	switch hevcNALType(payload[0]) {
	case hevcAP:
		rest := payload[2:]
		for len(rest) >= 2 {
			size := int(rest[0])<<8 | int(rest[1])
			if size < 2 || len(rest) < 2+size {
				d.damaged = true
				return
			}
			d.take(rest[2 : 2+size])
			rest = rest[2+size:]
		}
	case hevcFU:
		if len(payload) < 3 {
			d.damaged = true
			return
		}
		rest, fu := payload[3:], payload[2]
		start, end := fu&0x80 != 0, fu&0x40 != 0
		switch {
		case start:
			// 重建 NAL 头：保留 F 和 LayerId 的最高位、以及第二字节（LayerId 低位和 TID），类型取 FU 头里的。
			nal := make([]byte, 2, 2+len(rest))
			nal[0] = payload[0]&0x81 | (fu&0x3f)<<1
			nal[1] = payload[1]
			d.fragment = append(nal, rest...)
		case d.fragment != nil:
			d.fragment = append(d.fragment, rest...)
		default:
			d.damaged = true
			return
		}
		if end {
			nal := d.fragment
			d.fragment = nil
			d.take(nal)
		}
	default:
		d.take(payload)
	}
}

// take 把一个完整 NAL 加入当前帧（复制）。
func (d *HEVCDepacketizer) take(nal []byte) {
	if len(nal) < 2 {
		d.damaged = true
		return
	}
	d.unit = append(d.unit, append([]byte(nil), nal...))
}

// HEVCSize 从 SPS NAL（含 2 字节头）读出裁剪后的画面尺寸和 "hev1.…" 字符串。
func HEVCSize(sps []byte) (w, h int, codec string, ok bool) {
	seq, ok := readHEVCSequence(sps)
	if !ok {
		return 0, 0, "", false
	}
	return seq.w, seq.h, seq.codec, true
}

type hevcSequence struct {
	w, h   int
	chroma uint32 // chroma_format_idc，Mac 发的是 3（4:4:4）
	codec  string
}

// readHEVCSequence 读 SPS 的 RBSP 直到 conformance window（H.265 7.3.2.2.1）。
func readHEVCSequence(sps []byte) (hevcSequence, bool) {
	fail := hevcSequence{}
	if len(sps) < 2 || hevcNALType(sps[0]) != hevcSPS {
		return fail, false
	}
	r := &bitReader{data: rbsp(sps), at: 16}
	if !r.skip(4) { // sps_video_parameter_set_id
		return fail, false
	}
	subLayers, ok := r.bits(3) // sps_max_sub_layers_minus1
	if !ok || !r.skip(1) {     // sps_temporal_id_nesting_flag
		return fail, false
	}
	// profile_tier_level(1, sps_max_sub_layers_minus1)
	space, ok1 := r.bits(2)
	tier, ok2 := r.bit()
	profile, ok3 := r.bits(5)
	if !ok1 || !ok2 || !ok3 {
		return fail, false
	}
	var compat uint32
	for j := range 32 { // 第 j 个标志放在第 j 位
		b, ok := r.bit()
		if !ok {
			return fail, false
		}
		compat |= b << j
	}
	var constraints [6]byte
	for i := range constraints {
		b, ok := r.bits(8)
		if !ok {
			return fail, false
		}
		constraints[i] = byte(b)
	}
	level, ok := r.bits(8)
	if !ok {
		return fail, false
	}
	var present [8][2]uint32 // profile_present, level_present
	for i := range int(subLayers) {
		for k := range 2 {
			if present[i][k], ok = r.bit(); !ok {
				return fail, false
			}
		}
	}
	if subLayers > 0 && !r.skip(2*(8-int(subLayers))) {
		return fail, false
	}
	for i := range int(subLayers) {
		if !r.skip(88*int(present[i][0]) + 8*int(present[i][1])) {
			return fail, false
		}
	}
	if _, ok := r.ue(); !ok { // sps_seq_parameter_set_id
		return fail, false
	}
	chroma, ok := r.ue()
	if !ok {
		return fail, false
	}
	if chroma == 3 && !r.skip(1) { // separate_colour_plane_flag
		return fail, false
	}
	wu, ok1 := r.ue()
	hu, ok2 := r.ue()
	if !ok1 || !ok2 {
		return fail, false
	}
	width, height := int64(wu), int64(hu)
	crop, ok := r.bit()
	if !ok {
		return fail, false
	}
	if crop == 1 {
		var c [4]uint32
		for i := range c {
			if c[i], ok = r.ue(); !ok {
				return fail, false
			}
		}
		subW, subH := int64(1), int64(1)
		switch chroma {
		case 1:
			subW, subH = 2, 2
		case 2:
			subW, subH = 2, 1
		}
		width -= subW * (int64(c[0]) + int64(c[1]))
		height -= subH * (int64(c[2]) + int64(c[3]))
	}
	if width <= 0 || height <= 0 || width > 0xffff || height > 0xffff {
		return fail, false
	}

	tierName := "L"
	if tier == 1 {
		tierName = "H"
	}
	kept := len(constraints) // 去掉末尾的零字节
	for kept > 0 && constraints[kept-1] == 0 {
		kept--
	}
	codec := fmt.Sprintf("hev1.%s%d.%X.%s%d", [4]string{"", "A", "B", "C"}[space], profile, compat, tierName, level)
	for _, b := range constraints[:kept] {
		codec += fmt.Sprintf(".%X", b)
	}
	return hevcSequence{w: int(width), h: int(height), chroma: chroma, codec: codec}, true
}
