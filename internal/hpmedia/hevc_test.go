package hpmedia

import (
	"bytes"
	"math/rand"
	"testing"
)

// 取自 zDesk 的 hevc-444-64x48 样本（Mac 的 VideoToolbox 4:4:4 编码）：VPS、SPS、PPS，均带 2 字节 NAL 头。
const (
	hevcVPSHex = "40010c01ffff0408000003009e0800000300001e928090"
	hevcSPSHex = "4201010408000003009e0800000300001e90041062cb255c995e02dc08080410000003001000000300a080"
	hevcPPSHex = "4401c17318310890"
)

var (
	hevcIDR   = []byte{0x26, 0x01, 0xaf, 0x08, 0x40, 0x00, 0x7c, 0x31, 0x55, 0x90} // IDR_W_RADL
	hevcTrail = []byte{0x02, 0x01, 0xd0, 0x0b, 0x27, 0x4f, 0x92}                   // TRAIL_R
)

func hevcHdr(seq uint16, ts uint32, marker bool) RTPHeader {
	h := hdr(seq, ts, marker)
	h.PayloadType = 100
	return h
}

// hevcFragments 把 NAL 拆成 n 个 FU：第一个带 S，最后一个带 E。
func hevcFragments(nal []byte, n int) [][]byte {
	body := nal[2:]
	var out [][]byte
	for i := range n {
		part := body[i*len(body)/n : (i+1)*len(body)/n]
		fu := nal[0] >> 1 & 0x3f
		if i == 0 {
			fu |= 0x80
		}
		if i == n-1 {
			fu |= 0x40
		}
		out = append(out, append([]byte{nal[0]&0x81 | hevcFU<<1, nal[1], fu}, part...))
	}
	return out
}

func hevcAggregate(nals ...[]byte) []byte {
	ap := []byte{hevcAP << 1, 0x01}
	for _, n := range nals {
		ap = append(ap, byte(len(n)>>8), byte(len(n)))
		ap = append(ap, n...)
	}
	return ap
}

func TestHEVCSize(t *testing.T) {
	seq, ok := readHEVCSequence(unhex(t, hevcSPSHex))
	if !ok || seq.w != 64 || seq.h != 48 || seq.chroma != 3 || seq.codec != "hev1.4.10.L30.9E.8" {
		t.Fatalf("SPS：%+v %v", seq, ok)
	}
	w, h, c, ok := HEVCSize(unhex(t, hevcSPSHex))
	if !ok || w != 64 || h != 48 || c != "hev1.4.10.L30.9E.8" {
		t.Errorf("HEVCSize：%d×%d %s %v", w, h, c, ok)
	}
	// 不是 SPS 的 NAL 不读。
	if _, _, _, ok := HEVCSize(unhex(t, hevcPPSHex)); ok {
		t.Error("PPS 应失败")
	}
	if _, _, _, ok := HEVCSize(unhex(t, hevcVPSHex)); ok {
		t.Error("VPS 应失败")
	}
	sps := unhex(t, hevcSPSHex)
	for n := range 21 { // 宽高和 conformance window 在第 21 字节读完，更短的都应失败
		if _, _, _, ok := HEVCSize(sps[:n]); ok {
			t.Errorf("截到 %d 字节应失败", n)
		}
	}
}

// 构造 4:2:0 带裁剪的 SPS：1920×1088 裁成 1920×1080（conformance window 底部 4 个色度行 = 8 个亮度行）。
func TestHEVCSizeCropped(t *testing.T) {
	var w bitWriter
	put := func(v uint64, n int) {
		for i := n - 1; i >= 0; i-- {
			w.bit(uint32(v >> i & 1))
		}
	}
	put(0, 4) // vps id
	put(0, 3) // max_sub_layers_minus1
	put(1, 1) // temporal_id_nesting
	put(0, 2) // profile space
	put(0, 1) // tier
	put(1, 5) // profile Main
	put(0x60000000, 32)
	put(0x900000000000, 48)
	put(120, 8) // level 4.0
	w.ue(0)     // sps id
	w.ue(1)     // chroma_format_idc 4:2:0
	w.ue(1920)
	w.ue(1088)
	w.bit(1) // conformance_window_flag
	w.ue(0)
	w.ue(0)
	w.ue(0)
	w.ue(4)
	sps := append([]byte{0x42, 0x01}, w.data...)
	seq, ok := readHEVCSequence(sps)
	if !ok || seq.w != 1920 || seq.h != 1080 || seq.chroma != 1 {
		t.Fatalf("裁剪后：%+v %v", seq, ok)
	}
	if seq.codec != "hev1.1.6.L120.90" {
		t.Errorf("codec %q", seq.codec)
	}
}

func TestHEVCDepacketizerSingleAndAggregate(t *testing.T) {
	vps, sps, pps := unhex(t, hevcVPSHex), unhex(t, hevcSPSHex), unhex(t, hevcPPSHex)
	d := NewHEVCDepacketizer()
	step := func(h RTPHeader, p []byte, want AccessUnit, wantLost bool) {
		t.Helper()
		u, lost := d.Push(h, p)
		if lost != wantLost || !sameUnit(u, want) {
			t.Fatalf("序号 %d：得到 %x lost=%v", h.Sequence, u, lost)
		}
	}
	// 一帧由多个单 NAL 包拼成，marker 结束；起始处的参数集和 IRAP 使其成为同步点。
	step(hevcHdr(1, 0, false), vps, nil, false)
	step(hevcHdr(2, 0, false), sps, nil, false)
	step(hevcHdr(3, 0, false), pps, nil, false)
	step(hevcHdr(4, 0, true), hevcIDR, AccessUnit{vps, sps, pps, hevcIDR}, false)
	step(hevcHdr(5, 3000, true), hevcTrail, AccessUnit{hevcTrail}, false)
	// 聚合包。
	step(hevcHdr(6, 6000, false), hevcAggregate(vps, sps, pps), nil, false)
	step(hevcHdr(7, 6000, true), hevcIDR, AccessUnit{vps, sps, pps, hevcIDR}, false)
	step(hevcHdr(8, 9000, true), hevcAggregate(hevcTrail, hevcTrail), AccessUnit{hevcTrail, hevcTrail}, false)

	// 聚合包长度字段越界、长度小于 NAL 头：这一帧损坏。
	for _, bad := range [][]byte{
		append([]byte{hevcAP << 1, 0x01, 0, 50}, hevcTrail...),
		append([]byte{hevcAP << 1, 0x01, 0, 1}, 0x02),
		append([]byte{hevcAP << 1, 0x01, 0, 0}, hevcTrail...),
	} {
		d = NewHEVCDepacketizer()
		if u, lost := d.Push(hevcHdr(1, 0, true), bad); u != nil || !lost {
			t.Fatalf("越界应判损坏：%x %v", u, lost)
		}
	}
}

func TestHEVCDepacketizerFragments(t *testing.T) {
	// 起始、中间、结束三片重组，并保留 TID（第二字节低 3 位）和 F 位。
	idr := []byte{0x26, 0x03, 0xaf, 0x08, 0x40, 0x00, 0x7c, 0x31, 0x55, 0x90, 0x11}
	frags := hevcFragments(idr, 3)
	if frags[0][2] != 0x80|19 || frags[1][2] != 19 || frags[2][2] != 0x40|19 {
		t.Fatalf("测试数据的 FU 头不对：%x", frags)
	}
	d := NewHEVCDepacketizer()
	for i, f := range frags[:2] {
		if u, lost := d.Push(hevcHdr(uint16(i+1), 0, false), f); u != nil || lost {
			t.Fatalf("片 %d 不应有输出", i)
		}
	}
	u, lost := d.Push(hevcHdr(3, 0, true), frags[2])
	if lost || !sameUnit(u, AccessUnit{idr}) {
		t.Fatalf("重组：%x %v", u, lost)
	}

	// F 位和 LayerId 最高位保留，类型取 FU 头里的。
	flagged := []byte{0xa7, 0x01, 0xaa, 0xbb} // F=1，类型 19（IDR），LayerId 最高位 1，TID 1
	d = NewHEVCDepacketizer()
	frags = hevcFragments(flagged, 2)
	d.Push(hevcHdr(1, 0, false), frags[0])
	u, _ = d.Push(hevcHdr(2, 0, true), frags[1])
	if !sameUnit(u, AccessUnit{flagged}) {
		t.Fatalf("NAL 头：%x", u)
	}

	// 起始片和结束片在同一个 FU 里。
	d = NewHEVCDepacketizer()
	one := []byte{hevcFU << 1, 0x01, 0xc0 | 19, 0xaa, 0xbb}
	u, _ = d.Push(hevcHdr(1, 0, true), one)
	if !sameUnit(u, AccessUnit{{0x26, 0x01, 0xaa, 0xbb}}) {
		t.Fatalf("单片 FU：%x", u)
	}

	// FU 过短。
	for _, short := range [][]byte{{hevcFU << 1}, {hevcFU << 1, 0x01}} {
		d = NewHEVCDepacketizer()
		if u, lost := d.Push(hevcHdr(1, 0, true), short); u != nil || !lost {
			t.Fatalf("过短的 FU 应判损坏：%x %v", short, lost)
		}
	}
}

func TestHEVCDepacketizerMissingFragmentStart(t *testing.T) {
	d := NewHEVCDepacketizer()
	frags := hevcFragments(hevcIDR, 3)
	// 序号连续，但没有起始片：这一帧损坏，未同步时请求关键帧。
	if u, lost := d.Push(hevcHdr(1, 0, false), frags[1]); u != nil || lost {
		t.Fatal("中间片不应有输出")
	}
	if u, lost := d.Push(hevcHdr(2, 0, true), frags[2]); u != nil || !lost {
		t.Fatalf("缺起始片：%x %v", u, lost)
	}
	// 之后一个完整的 IDR 恢复。
	u, lost := d.Push(hevcHdr(3, 100, true), hevcIDR)
	if lost || !sameUnit(u, AccessUnit{hevcIDR}) {
		t.Fatalf("恢复：%x %v", u, lost)
	}
	// 已同步时缺起始片的帧作废，但不请求关键帧。
	d.Push(hevcHdr(4, 200, false), frags[1])
	if u, lost := d.Push(hevcHdr(5, 200, true), frags[2]); u != nil || lost {
		t.Fatalf("已同步：%x %v", u, lost)
	}
	// 只有起始片没有结束片，marker 包到了：作废。
	d.Push(hevcHdr(6, 300, false), frags[0])
	if u, lost := d.Push(hevcHdr(7, 300, true), hevcTrail); u != nil || lost {
		t.Fatalf("未结束的分片：%x %v", u, lost)
	}
}

func TestHEVCDepacketizerLossAndResync(t *testing.T) {
	d := NewHEVCDepacketizer()
	if u, lost := d.Push(hevcHdr(1, 0, true), hevcIDR); lost || u == nil {
		t.Fatal("首个 IDR 应直接输出")
	}
	if u, lost := d.Push(hevcHdr(2, 100, true), hevcTrail); lost || u == nil {
		t.Fatal("同步后的普通帧应输出")
	}
	// 序号 3 丢了：所在帧作废并请求关键帧。
	if u, lost := d.Push(hevcHdr(4, 200, true), hevcTrail); u != nil || !lost {
		t.Fatalf("丢包：%x %v", u, lost)
	}
	// 之后的普通帧继续丢弃，并继续请求关键帧。
	if u, lost := d.Push(hevcHdr(5, 300, true), hevcTrail); u != nil || !lost {
		t.Fatalf("未同步的普通帧：%x %v", u, lost)
	}
	// 缺 marker 的普通帧，不请求，等到 marker。
	if u, lost := d.Push(hevcHdr(6, 400, false), hevcTrail); u != nil || lost {
		t.Fatal("没有 marker 时不应判定")
	}
	// 同步点：整帧含 IRAP。CRA（21）、BLA（16）也算。
	cra := []byte{21 << 1, 0x01, 0x80, 0x01}
	u, lost := d.Push(hevcHdr(7, 500, true), cra)
	if lost || !sameUnit(u, AccessUnit{cra}) {
		t.Fatalf("CRA 应作为同步点：%x %v", u, lost)
	}
	if u, lost := d.Push(hevcHdr(8, 600, true), hevcTrail); lost || u == nil {
		t.Fatal("同步后恢复输出")
	}
	// 只有参数集的帧也是同步点（Mac 把参数集放在 IDR 之前的同一帧里，这里单独验证判断）。
	d.Push(hevcHdr(10, 700, true), hevcTrail) // 丢了 9
	u, lost = d.Push(hevcHdr(11, 800, true), unhex(t, hevcVPSHex))
	if lost || u == nil {
		t.Fatalf("参数集应作为同步点：%x %v", u, lost)
	}
	// 丢包发生在一帧中间（这一帧同时是 IDR）：整帧作废。
	d.Push(hevcHdr(12, 900, false), hevcFragments(hevcIDR, 2)[0])
	if u, lost := d.Push(hevcHdr(14, 900, true), hevcFragments(hevcIDR, 2)[1]); u != nil || !lost {
		t.Fatalf("帧内丢包：%x %v", u, lost)
	}
}

func TestHEVCDepacketizerTimestampChange(t *testing.T) {
	// 第一帧只有起始分片，没等到 marker 就换了时间戳：作废。
	d := NewHEVCDepacketizer()
	frags := hevcFragments(hevcIDR, 2)
	if u, lost := d.Push(hevcHdr(1, 0, false), frags[0]); u != nil || lost {
		t.Fatal("不应有输出")
	}
	u, _ := d.Push(hevcHdr(2, 100, true), hevcIDR)
	if !sameUnit(u, AccessUnit{hevcIDR}) {
		t.Fatalf("新帧不应带上一帧的内容：%x", u)
	}
	// 缺 marker 的帧，时间戳变化后作废而不是并入下一帧。
	d = NewHEVCDepacketizer()
	d.Push(hevcHdr(1, 0, true), hevcIDR)
	d.Push(hevcHdr(2, 100, false), hevcTrail)
	u, lost := d.Push(hevcHdr(3, 200, true), hevcTrail)
	if !sameUnit(u, AccessUnit{hevcTrail}) || lost {
		t.Fatalf("上一帧应作废：%x %v", u, lost)
	}
}

func TestHEVCDepacketizerDuplicatesAndOutputIndependent(t *testing.T) {
	d := NewHEVCDepacketizer()
	payload := append([]byte(nil), hevcIDR...)
	u, _ := d.Push(hevcHdr(10, 0, true), payload)
	for i := range payload {
		payload[i] = 0xee
	}
	if !sameUnit(u, AccessUnit{hevcIDR}) {
		t.Fatal("输出不应引用调用方缓冲区")
	}
	// 重复和迟到的包丢弃，不当作丢包，也不影响当前帧。
	d.Push(hevcHdr(11, 100, false), hevcFragments(hevcTrail, 2)[0])
	for _, seq := range []uint16{10, 11, 9, 1} {
		if u, lost := d.Push(hevcHdr(seq, 100, true), hevcTrail); u != nil || lost {
			t.Fatalf("序号 %d 应被丢弃：%x %v", seq, u, lost)
		}
	}
	u, lost := d.Push(hevcHdr(12, 100, true), hevcFragments(hevcTrail, 2)[1])
	if lost || !sameUnit(u, AccessUnit{hevcTrail}) {
		t.Fatalf("丢弃重复包后应能完成这一帧：%x %v", u, lost)
	}
	// 序号回绕。
	d = NewHEVCDepacketizer()
	d.Push(hevcHdr(0xffff, 0, true), hevcIDR)
	if u, lost := d.Push(hevcHdr(0, 100, true), hevcTrail); lost || u == nil {
		t.Fatal("回绕后的连续序号不是丢包")
	}
}

func TestHEVCDepacketizerNewSSRC(t *testing.T) {
	d := NewHEVCDepacketizer()
	d.Push(hevcHdr(1, 0, true), hevcIDR)
	d.Push(hevcHdr(5, 100, true), hevcTrail) // 缺口，失去同步
	h := hevcHdr(1000, 7, true)
	h.SSRC = 77
	u, lost := d.Push(h, hevcIDR)
	if lost || !sameUnit(u, AccessUnit{hevcIDR}) {
		t.Fatalf("新 SSRC 的 IDR 应直接输出：%x %v", u, lost)
	}
}

func TestHEVCDepacketizerRobust(t *testing.T) {
	payloads := [][]byte{
		nil, {}, {0x60}, {0x62}, {0x62, 0x01}, {0x62, 0x01, 0x93}, {0x60, 0x01, 0}, {0x60, 0x01, 0, 1},
		{0x60, 0x01, 0, 2, 0x02}, {0x26}, {0x26, 0x01},
	}
	rng := rand.New(rand.NewSource(1))
	for range 2000 {
		b := make([]byte, rng.Intn(80))
		rng.Read(b)
		payloads = append(payloads, b)
	}
	d := NewHEVCDepacketizer()
	var seq uint16
	for i, p := range payloads {
		seq++
		if i%7 == 0 {
			seq += 2
		}
		d.Push(hevcHdr(seq, uint32(i/3), i%3 == 2), p)
		HEVCSize(p)
	}
	sps := unhex(t, hevcSPSHex)
	for n := range len(sps) + 1 {
		HEVCSize(sps[:n])
	}
	for i := range 300 { // 篡改真实 SPS
		b := append([]byte(nil), sps...)
		b[rng.Intn(len(b))] = byte(i)
		HEVCSize(b)
	}
	if !bytes.Equal(unhex(t, hevcSPSHex), sps) {
		t.Fatal("测试数据被改动")
	}
}
