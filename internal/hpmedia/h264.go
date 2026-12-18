// 本文件的 H.264 拆包、描述单元（NAL 18）解析和 SPS 读写移植自 zDesk
// （https://github.com/andrewtheguy/zdesk）的 vnc_apple_media.rs，MIT 许可，
// 见同目录 LICENSE-zdesk。只移植单 tile 的 H.264，不含条带和 refresh；HEVC 见 hevc.go。

package hpmedia

import (
	"bytes"
	"fmt"
)

// NAL 类型。
const (
	h264IDR         = 5
	h264SPS         = 7
	h264PPS         = 8
	h264Description = 18 // Mac 在关键帧开头发的 avc1 样本描述
	h264STAPA       = 24
	h264FUA         = 28
)

// AccessUnit 是一帧的 NAL 单元，按顺序，不带起始码。
type AccessUnit [][]byte

// H264Depacketizer 把单 tile H.264 的 RTP 负载拼成访问单元。不是并发安全的。
//
// 一帧在 marker 包结束，或时间戳变化时结束；序号缺口使所在帧作废。
// 丢包后丢弃一切，直到含 IDR 或参数集的完整帧（H.264 不认 refresh）。
type H264Depacketizer struct {
	ssrc    uint32
	hasSSRC bool

	nextSeq uint16
	hasSeq  bool
	ts      uint32
	hasTS   bool

	unit     AccessUnit
	fragment []byte // 正在拼的 FU-A；非 nil 表示有未结束的分片
	damaged  bool
	synced   bool
}

// NewH264Depacketizer 返回一个新的拆包器。
func NewH264Depacketizer() *H264Depacketizer { return &H264Depacketizer{} }

// Push 处理一个已认证的包。返回值三选一：nil, false（还没完整的一帧）；
// unit, false（完整且可解码的一帧）；nil, true（丢包，应向 Mac 请求关键帧）。
func (d *H264Depacketizer) Push(h RTPHeader, payload []byte) (AccessUnit, bool) {
	if !d.hasSSRC || d.ssrc != h.SSRC {
		*d = H264Depacketizer{ssrc: h.SSRC, hasSSRC: true}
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
func (d *H264Depacketizer) judge(unit AccessUnit) bool {
	if !d.synced {
		for _, nal := range unit {
			if t := nal[0] & 0x1f; t == h264IDR || t == h264SPS || t == h264PPS {
				d.synced = true
				break
			}
		}
	}
	return d.synced
}

// finish 结束当前帧：完整则返回，否则返回 nil。
func (d *H264Depacketizer) finish() AccessUnit {
	unit := d.unit
	damaged := d.damaged || d.fragment != nil
	d.unit, d.damaged, d.fragment = nil, false, nil
	if damaged || len(unit) == 0 {
		return nil
	}
	return unit
}

func (d *H264Depacketizer) parse(payload []byte) {
	if len(payload) == 0 {
		d.damaged = true
		return
	}
	switch payload[0] & 0x1f {
	case h264STAPA:
		rest := payload[1:]
		for len(rest) >= 2 {
			size := int(rest[0])<<8 | int(rest[1])
			if size == 0 || len(rest) < 2+size {
				d.damaged = true
				return
			}
			d.take(rest[2 : 2+size])
			rest = rest[2+size:]
		}
	case h264FUA:
		if len(payload) < 2 {
			d.damaged = true
			return
		}
		rest, fu := payload[2:], payload[1]
		start, end := fu&0x80 != 0, fu&0x40 != 0
		switch {
		case start:
			nal := make([]byte, 1, 1+len(rest))
			nal[0] = payload[0]&0xe0 | fu&0x1f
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

// take 把一个完整 NAL 加入当前帧（复制）；类型 18 展开成其中的参数集。
func (d *H264Depacketizer) take(nal []byte) {
	if len(nal) == 0 {
		d.damaged = true
		return
	}
	if nal[0]&0x1f != h264Description {
		d.unit = append(d.unit, append([]byte(nil), nal...))
		return
	}
	sets, ok := h264ParameterSets(nal)
	if !ok {
		d.damaged = true
		return
	}
	d.unit = append(d.unit, sets...)
}

// AnnexB 把访问单元写成带 4 字节起始码的字节。
func AnnexB(u AccessUnit) []byte {
	n := 0
	for _, nal := range u {
		n += 4 + len(nal)
	}
	out := make([]byte, 0, n)
	for _, nal := range u {
		out = append(out, 0, 0, 0, 1)
		out = append(out, nal...)
	}
	return out
}

// H264Size 从 SPS NAL（含 1 字节头）读出裁剪后的画面尺寸和 "avc1.PPCCLL" 字符串。
func H264Size(sps []byte) (w, h int, codec string, ok bool) {
	data := rbsp(sps)
	if len(data) < 4 {
		return 0, 0, "", false
	}
	data = data[1:]
	seq, ok := readH264Sequence(data[0], &bitReader{data: data, at: 24})
	if !ok {
		return 0, 0, "", false
	}
	return seq.w, seq.h, fmt.Sprintf("avc1.%02X%02X%02X", data[0], data[1], data[2]), true
}

// h264ParameterSets 从类型 18 的描述单元里取出 SPS/PPS（各自带 NAL 头）。
// 4 个字节之后是 avc1 样本描述，其中 avcC 盒子带参数集。SPS 会被改写成声明按解码顺序输出。
func h264ParameterSets(description []byte) ([][]byte, bool) {
	i := bytes.Index(description, []byte("avcC"))
	if i < 0 {
		return nil, false
	}
	record := description[i+4:]
	var sets [][]byte
	// 版本、profile、兼容性、level、长度字段之后是 SPS（个数 5 位）和 PPS（个数 8 位）。
	at := 5
	for _, mask := range [2]byte{0x1f, 0xff} {
		if at >= len(record) {
			return nil, false
		}
		count := int(record[at] & mask)
		at++
		for range count {
			if at+2 > len(record) {
				return nil, false
			}
			size := int(record[at])<<8 | int(record[at+1])
			if at+2+size > len(record) || size == 0 {
				return nil, false
			}
			set := record[at+2 : at+2+size]
			if set[0]&0x1f == h264SPS {
				if w := h264InDecodingOrder(set); w != nil {
					set = w
				}
			}
			sets = append(sets, append([]byte(nil), set...))
			at += 2 + size
		}
	}
	return sets, len(sets) > 0
}

// bitReader 按位读 RBSP，越界时返回失败。
type bitReader struct {
	data []byte
	at   int
}

func (r *bitReader) bit() (uint32, bool) {
	if r.at/8 >= len(r.data) {
		return 0, false
	}
	b := (r.data[r.at/8] >> (7 - r.at%8)) & 1
	r.at++
	return uint32(b), true
}

func (r *bitReader) bits(n int) (uint64, bool) {
	var v uint64
	for range n {
		b, ok := r.bit()
		if !ok {
			return 0, false
		}
		v = v<<1 | uint64(b)
	}
	return v, true
}

func (r *bitReader) skip(n int) bool {
	r.at += n
	return r.at <= len(r.data)*8
}

// ue 读无符号 Exp-Golomb。
func (r *bitReader) ue() (uint32, bool) {
	zeros := 0
	for {
		b, ok := r.bit()
		if !ok {
			return 0, false
		}
		if b == 1 {
			break
		}
		if zeros++; zeros > 31 {
			return 0, false
		}
	}
	v, ok := r.bits(zeros)
	if !ok {
		return 0, false
	}
	return uint32(1<<zeros - 1 + v), true
}

// se 读有符号 Exp-Golomb。
func (r *bitReader) se() (int64, bool) {
	c, ok := r.ue()
	if !ok {
		return 0, false
	}
	if c%2 == 1 {
		return (int64(c) + 1) / 2, true
	}
	return -int64(c) / 2, true
}

// rbsp 去掉 NAL 负载里的防竞争字节（NAL 头一并保留在输出开头，调用方自行跳过）。
// 注意：传入含 1 字节头的 NAL，输出同样含该头。
func rbsp(nal []byte) []byte {
	out := make([]byte, 0, len(nal))
	zeros := 0
	for i, b := range nal {
		if i > 0 && zeros >= 2 && b == 3 {
			zeros = 0
			continue
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
		out = append(out, b)
	}
	return out
}

type h264Sequence struct {
	w, h           int
	maxNumRefFrame uint32
}

// readH264Sequence 读 SPS 的 RBSP（level 之后）直到 VUI 之前，r 停在 VUI 起点（H.264 7.3.2.1.1）。
func readH264Sequence(profile byte, r *bitReader) (h264Sequence, bool) {
	var seq h264Sequence
	fail := h264Sequence{}
	if _, ok := r.ue(); !ok { // seq_parameter_set_id
		return fail, false
	}
	chroma := uint32(1)
	switch profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		var ok bool
		if chroma, ok = r.ue(); !ok {
			return fail, false
		}
		if chroma == 3 && !r.skip(1) { // separate_colour_plane_flag
			return fail, false
		}
		for range 2 { // bit_depth_luma/chroma_minus8
			if _, ok := r.ue(); !ok {
				return fail, false
			}
		}
		if !r.skip(1) { // qpprime_y_zero_transform_bypass_flag
			return fail, false
		}
		present, ok := r.bit()
		if !ok {
			return fail, false
		}
		if present == 1 {
			lists := 8
			if chroma == 3 {
				lists = 12
			}
			for list := range lists {
				b, ok := r.bit()
				if !ok {
					return fail, false
				}
				if b == 0 {
					continue
				}
				size := 16
				if list >= 6 {
					size = 64
				}
				last, next := int64(8), int64(8)
				for range size {
					if next != 0 {
						delta, ok := r.se()
						if !ok {
							return fail, false
						}
						next = ((last+delta)%256 + 256) % 256
					}
					if next != 0 {
						last = next
					}
				}
			}
		}
	}
	if _, ok := r.ue(); !ok { // log2_max_frame_num_minus4
		return fail, false
	}
	pocType, ok := r.ue()
	if !ok {
		return fail, false
	}
	switch pocType {
	case 0:
		if _, ok := r.ue(); !ok {
			return fail, false
		}
	case 1:
		if !r.skip(1) {
			return fail, false
		}
		for range 2 {
			if _, ok := r.se(); !ok {
				return fail, false
			}
		}
		n, ok := r.ue()
		if !ok {
			return fail, false
		}
		for range n {
			if _, ok := r.se(); !ok {
				return fail, false
			}
		}
	}
	if seq.maxNumRefFrame, ok = r.ue(); !ok {
		return fail, false
	}
	if !r.skip(1) { // gaps_in_frame_num_value_allowed_flag
		return fail, false
	}
	wm, ok1 := r.ue()
	hm, ok2 := r.ue()
	if !ok1 || !ok2 {
		return fail, false
	}
	framesOnly, ok := r.bit()
	if !ok {
		return fail, false
	}
	if framesOnly == 0 && !r.skip(1) { // mb_adaptive_frame_field_flag
		return fail, false
	}
	width := (int64(wm) + 1) * 16
	height := (int64(hm) + 1) * 16 * int64(2-framesOnly)
	if !r.skip(1) { // direct_8x8_inference_flag
		return fail, false
	}
	var cropW, cropH int64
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
		cropW = subW * (int64(c[0]) + int64(c[1]))
		cropH = subH * int64(2-framesOnly) * (int64(c[2]) + int64(c[3]))
	}
	width -= cropW
	height -= cropH
	if width <= 0 || height <= 0 || width > 0xffff || height > 0xffff {
		return fail, false
	}
	seq.w, seq.h = int(width), int(height)
	return seq, true
}

// bitWriter 按位写 RBSP。
type bitWriter struct {
	data []byte
	bits int
}

func (w *bitWriter) bit(b uint32) {
	if w.bits%8 == 0 {
		w.data = append(w.data, 0)
	}
	if b != 0 {
		w.data[len(w.data)-1] |= 0x80 >> (w.bits % 8)
	}
	w.bits++
}

func (w *bitWriter) ue(v uint32) {
	code := uint64(v) + 1
	length := 0
	for c := code; c > 0; c >>= 1 {
		length++
	}
	for range length - 1 {
		w.bit(0)
	}
	for at := length - 1; at >= 0; at-- {
		w.bit(uint32(code>>at) & 1)
	}
}

// h264InDecodingOrder 把 Mac 的 SPS（含 1 字节头）改写成带
// bitstream_restriction（max_num_reorder_frames = 0）的 SPS，避免解码器缓存最多 16 帧才输出。
// 已带 restriction、没有 VUI、含 HRD 或无法读取时返回 nil，调用方保留原样。
func h264InDecodingOrder(sps []byte) []byte {
	all := rbsp(sps)
	if len(all) < 4 {
		return nil
	}
	data := all[1:]
	r := &bitReader{data: data, at: 24}
	seq, ok := readH264Sequence(data[0], r)
	if !ok {
		return nil
	}
	// vui_parameters（H.264 E.1.1），读到最后一个标志。
	flag := func() bool { b, ok := r.bit(); return ok && b == 1 }
	if !flag() { // vui_parameters_present_flag
		return nil
	}
	if flag() { // aspect_ratio_info_present_flag
		idc, ok := r.bits(8)
		if !ok {
			return nil
		}
		if idc == 255 && !r.skip(32) {
			return nil
		}
	}
	if flag() && !r.skip(1) { // overscan_info_present_flag
		return nil
	}
	if flag() { // video_signal_type_present_flag
		if !r.skip(4) {
			return nil
		}
		if flag() && !r.skip(24) {
			return nil
		}
	}
	if flag() { // chroma_loc_info_present_flag
		for range 2 {
			if _, ok := r.ue(); !ok {
				return nil
			}
		}
	}
	if flag() && !r.skip(65) { // timing_info_present_flag
		return nil
	}
	// 任一组 HRD 参数都不继续读。
	nal, vcl := flag(), flag()
	if nal || vcl {
		return nil
	}
	if !r.skip(1) { // pic_struct_present_flag
		return nil
	}
	restriction := r.at
	if b, ok := r.bit(); !ok || b == 1 {
		return nil
	}
	var w bitWriter
	src := &bitReader{data: data}
	for range restriction {
		b, ok := src.bit()
		if !ok {
			return nil
		}
		w.bit(b)
	}
	w.bit(1) // bitstream_restriction_flag
	w.bit(1) // motion_vectors_over_pic_boundaries_flag
	w.ue(2)  // max_bytes_per_pic_denom
	w.ue(1)  // max_bits_per_mb_denom
	w.ue(16) // log2_max_mv_length_horizontal
	w.ue(16) // log2_max_mv_length_vertical
	w.ue(0)  // max_num_reorder_frames
	w.ue(seq.maxNumRefFrame)
	w.bit(1) // rbsp_stop_one_bit，其后补零到字节边界
	// 重新加防竞争字节：两个 0 之后跟着 ≤3 的字节前插入 3。
	out := []byte{sps[0]}
	zeros := 0
	for _, b := range w.data {
		if zeros >= 2 && b <= 3 {
			out = append(out, 3)
			zeros = 0
		}
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
		out = append(out, b)
	}
	return out
}
