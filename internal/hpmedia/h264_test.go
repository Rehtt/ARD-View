package hpmedia

import (
	"bytes"
	"math/rand"
	"testing"
)

const (
	descriptionHex = "92e6c0a30000009761766331000000000000ffff0000000000000000000002000000020006400100004800000048000000000000000105482e32363400000000000000000000000000000000000000000000000000000018ffff0000002b6176634301640020ffe1001027640020ac1314340640869b8606808101000428ee3cb0fdf8f80000000012636f6c726e636c63000c000d000100000000"
	stripSPSHex    = "27640020ac1314340640869b86068081"
	wholeSPSHex    = "27640028ac1314601901ffe59b86068081"
	ppsHex         = "28ee3cb0"
)

var (
	idrSlice = []byte{0x25, 0xb8, 0x00, 0x40, 0x00, 0x89, 0xff, 0x7c}
	slice    = []byte{0x21, 0xe0, 0x08, 0x00, 0x45, 0x90, 0x92}
)

func hdr(seq uint16, ts uint32, marker bool) RTPHeader {
	return RTPHeader{PayloadType: 123, Marker: marker, Sequence: seq, Timestamp: ts, SSRC: 9}
}

func fragments(nal []byte) [2][]byte {
	first, second := nal[1:][:len(nal)/2], nal[1:][len(nal)/2:]
	kind := nal[0] & 0x1f
	return [2][]byte{
		append([]byte{nal[0]&0xe0 | h264FUA, 0x80 | kind}, first...),
		append([]byte{nal[0]&0xe0 | h264FUA, 0x40 | kind}, second...),
	}
}

func sameUnit(a, b AccessUnit) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

func TestH264ParameterSets(t *testing.T) {
	desc := unhex(t, descriptionHex)
	strip := unhex(t, stripSPSHex)
	wantSPS := h264InDecodingOrder(strip)
	if wantSPS == nil {
		t.Fatal("SPS 应能改写")
	}
	sets, ok := h264ParameterSets(desc)
	if !ok || len(sets) != 2 || !bytes.Equal(sets[0], wantSPS) || !bytes.Equal(sets[1], unhex(t, ppsHex)) {
		t.Fatalf("参数集不符：%x %v", sets, ok)
	}
	if _, ok := h264ParameterSets(desc[:120]); ok {
		t.Error("截断的描述应失败")
	}
	if _, ok := h264ParameterSets([]byte("\x92\xe6\xc0\xa3 no record")); ok {
		t.Error("没有 avcC 应失败")
	}
}

func TestH264Size(t *testing.T) {
	rewritten := h264InDecodingOrder(unhex(t, stripSPSHex))
	w, h, c, ok := H264Size(rewritten)
	if !ok || w != 1600 || h != 256 || c != "avc1.640020" {
		t.Errorf("改写后的 SPS：%d×%d %s %v", w, h, c, ok)
	}
	w, h, _, ok = H264Size(unhex(t, stripSPSHex))
	if !ok || w != 1600 || h != 256 {
		t.Errorf("原始 SPS：%d×%d %v", w, h, ok)
	}
	w, h, c, ok = H264Size(unhex(t, wholeSPSHex))
	if !ok || w != 1600 || h != 1000 || c != "avc1.640028" {
		t.Errorf("整屏 SPS：%d×%d %s %v", w, h, c, ok)
	}
	if _, _, _, ok := H264Size(rewritten[:6]); ok {
		t.Error("截断应失败")
	}
}

func TestH264InDecodingOrder(t *testing.T) {
	sent := unhex(t, stripSPSHex)
	got := h264InDecodingOrder(sent)
	if want := unhex(t, "27640020ac1314340640869b860680836822118d80"); !bytes.Equal(got, want) {
		t.Fatalf("改写结果 %x", got)
	}
	if h264InDecodingOrder(got) != nil {
		t.Error("已带 restriction 应返回不改")
	}
	if h264InDecodingOrder(sent[:9]) != nil {
		t.Error("截断应返回不改")
	}
	if h264InDecodingOrder(nil) != nil || h264InDecodingOrder([]byte{0x27}) != nil {
		t.Error("过短应返回不改")
	}
}

func TestH264DepacketizerWhole(t *testing.T) {
	whole, pps := unhex(t, wholeSPSHex), unhex(t, ppsHex)
	description := bytes.Join([][]byte{
		unhex(t, descriptionHex)[:4],
		[]byte("avcC\x01\x64\x00\x28\xff\xe1\x00\x11"),
		whole,
		[]byte("\x01\x00\x04"),
		pps,
	}, nil)
	sps := h264InDecodingOrder(whole)
	idr := fragments(idrSlice)
	d := NewH264Depacketizer()
	step := func(h RTPHeader, p []byte, want AccessUnit, wantLost bool) {
		t.Helper()
		u, lost := d.Push(h, p)
		if lost != wantLost || !sameUnit(u, want) {
			t.Fatalf("序号 %d：得到 %x lost=%v", h.Sequence, u, lost)
		}
	}
	step(hdr(1, 0, false), description, nil, false)
	step(hdr(2, 0, false), idr[0], nil, false)
	step(hdr(3, 0, true), idr[1], AccessUnit{sps, pps, idrSlice}, false)
	step(hdr(4, 400, true), slice, AccessUnit{slice}, false)
	step(hdr(6, 1200, true), slice, nil, true) // 序号 5 丢了
	refresh := hdr(7, 1600, true)
	refresh.Refresh = true
	step(refresh, slice, nil, true)
	step(hdr(8, 2000, false), idr[0], nil, false)
	step(hdr(9, 2000, true), idr[1], AccessUnit{idrSlice}, false)
}

func TestH264DepacketizerSTAPA(t *testing.T) {
	pps := unhex(t, ppsHex)
	stap := []byte{h264STAPA}
	for _, n := range [][]byte{pps, idrSlice} {
		stap = append(stap, byte(len(n)>>8), byte(len(n)))
		stap = append(stap, n...)
	}
	d := NewH264Depacketizer()
	u, lost := d.Push(hdr(1, 0, true), stap)
	if lost || !sameUnit(u, AccessUnit{pps, idrSlice}) {
		t.Fatalf("STAP-A：%x %v", u, lost)
	}
	// 长度字段越界：这一帧损坏，未同步时报丢包。
	bad := append([]byte{h264STAPA, 0, 50}, idrSlice...)
	d = NewH264Depacketizer()
	if u, lost := d.Push(hdr(1, 0, true), bad); u != nil || !lost {
		t.Fatalf("越界应判损坏：%x %v", u, lost)
	}
}

func TestH264DepacketizerTimestampChange(t *testing.T) {
	d := NewH264Depacketizer()
	idr := fragments(idrSlice)
	// 第一帧只有起始分片，没等到 marker 就换了时间戳：作废。
	if u, lost := d.Push(hdr(1, 0, false), idr[0]); u != nil || lost {
		t.Fatal("不应有输出")
	}
	u, _ := d.Push(hdr(2, 100, true), idrSlice)
	if u != nil {
		// 新帧是单包 IDR，完整且含 IDR，可输出；但不应包含上一帧的内容。
		if !sameUnit(u, AccessUnit{idrSlice}) {
			t.Fatalf("新帧内容不符：%x", u)
		}
	} else {
		t.Fatal("新帧应可输出")
	}
	// 一帧缺 marker，时间戳变化，上一帧作废而不是并入下一帧。
	d = NewH264Depacketizer()
	d.Push(hdr(1, 0, true), idrSlice)
	d.Push(hdr(2, 100, false), slice)
	u, lost := d.Push(hdr(3, 200, true), slice)
	if !sameUnit(u, AccessUnit{slice}) || lost {
		t.Fatalf("上一帧应作废：%x %v", u, lost)
	}
}

func TestH264DepacketizerNewSSRC(t *testing.T) {
	d := NewH264Depacketizer()
	d.Push(hdr(1, 0, true), idrSlice)
	d.Push(hdr(5, 100, true), slice) // 缺口，失去同步
	h := hdr(1000, 7, true)
	h.SSRC = 77
	u, lost := d.Push(h, idrSlice)
	if lost || !sameUnit(u, AccessUnit{idrSlice}) {
		t.Fatalf("新 SSRC 的 IDR 应直接输出：%x %v", u, lost)
	}
}

func TestH264DepacketizerLateAndOutputIndependent(t *testing.T) {
	d := NewH264Depacketizer()
	payload := append([]byte(nil), idrSlice...)
	u, _ := d.Push(hdr(10, 0, true), payload)
	for i := range payload {
		payload[i] = 0xee
	}
	if !sameUnit(u, AccessUnit{idrSlice}) {
		t.Fatal("输出不应引用调用方缓冲区")
	}
	if u, lost := d.Push(hdr(9, 0, true), idrSlice); u != nil || lost {
		t.Fatal("迟到的包应丢弃")
	}
}

func TestAnnexB(t *testing.T) {
	got := AnnexB(AccessUnit{{1, 2}, {3}})
	want := []byte{0, 0, 0, 1, 1, 2, 0, 0, 0, 1, 3}
	if !bytes.Equal(got, want) {
		t.Fatalf("%x", got)
	}
}

func TestH264DepacketizerRobust(t *testing.T) {
	desc := unhex(t, descriptionHex)
	payloads := [][]byte{
		nil, {}, {0x7c}, {0x7c, 0x85}, {0x7c, 0x05}, {0x78}, {0x78, 0}, {0x78, 0, 1},
		{0x92}, {0x92, 1, 2, 3}, desc[:60], desc[:120], desc[:len(desc)-1],
	}
	rng := rand.New(rand.NewSource(1))
	for range 2000 {
		b := make([]byte, rng.Intn(80))
		rng.Read(b)
		payloads = append(payloads, b)
	}
	for i := range 300 { // 截断和篡改描述
		b := append([]byte(nil), desc...)
		b = b[:rng.Intn(len(b)+1)]
		if len(b) > 0 {
			b[rng.Intn(len(b))] = byte(i)
		}
		payloads = append(payloads, b)
	}
	d := NewH264Depacketizer()
	var seq uint16
	for i, p := range payloads {
		seq++
		if i%7 == 0 {
			seq += 2
		}
		d.Push(hdr(seq, uint32(i/3), i%3 == 2), p)
		h264InDecodingOrder(p)
		H264Size(p)
	}
	// 随机截断真实 SPS。
	for _, s := range []string{stripSPSHex, wholeSPSHex} {
		sps := unhex(t, s)
		for n := range len(sps) + 1 {
			H264Size(sps[:n])
			h264InDecodingOrder(sps[:n])
		}
	}
}
