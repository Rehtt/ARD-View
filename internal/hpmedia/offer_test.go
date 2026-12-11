package hpmedia

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/hex"
	"io"
	"testing"
)

// 来自 zDesk：Apple 自己的协商器在 macOS 26.6 上产生的逐字节捕获。
const (
	capturedAudioBlob = "080110011a120885a2c6b70d1000180020ffbc0128003000320d56696365726f7920312e372e3040004a05080110ab024a0908ea1f1000188080014a0b080010c0d1e123188080204a0b08001080dac409188080064a0a08001080b489131880604a0b080010808ece1c188080104a0508101084204a0b08001080c2d72f188080404a05080410e4324a0b080010809bee02188080086880e0f084deafb6a3ee017002800100"
	capturedVideoBlob = "080110012af5010895a1c8a10b10001a7d087b120a0801100118c387032000120a0801100218c387032000120a0801100118c387032000120a0801100218c3870320001a47464c533b4d533a2d313b4c463a2d313b4c54523b43414241433b504f533a303b454f443a313b4854533a323b52523a333b41523a342f332c352f383b58523a342f332c352f383b20011a5c0864120a0801100118c387032000120a0801100218c3870320001a3e464c533b4c463a2d313b504f533a353b454f443a313b4854533a323b52523a333b504f53453a343b41523a342f332c352f383b58523a342f332c352f383b200e20c00c28e80730043801403f48016001320d56696365726f7920312e372e3040004a0a08001080b489131880604a05080110ab024a0908ea1f1000188080014a0b080010c0d1e123188080204a0b08001080dac409188080064a0b080010808ece1c188080104a0508101084204a0b08001080c2d72f188080404a05080410e4324a0b080010809bee0218808008688080e7dedfafb6a3ee017002800100"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBlobsMatchApple(t *testing.T) {
	if got := audioOfferBlob(3606155525); !bytes.Equal(got, unhex(t, capturedAudioBlob)) {
		t.Errorf("音频 blob 不一致")
	}
	if got := videoOfferBlob(3023179925, 1600, 1000, 4, HEVC); !bytes.Equal(got, unhex(t, capturedVideoBlob)) {
		t.Errorf("视频 blob 不一致")
	}
}

type pbField struct {
	num uint64
	v   uint64 // 变长整数
	b   []byte // 长度前缀字段
}

// readFields 独立读取 protobuf 顶层字段。
func readFields(t *testing.T, b []byte) []pbField {
	t.Helper()
	var out []pbField
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 {
			t.Fatal("坏 varint")
		}
		b = b[n:]
		switch tag & 7 {
		case 0:
			v, n := binary.Uvarint(b)
			if n <= 0 {
				t.Fatal("坏 varint")
			}
			b = b[n:]
			out = append(out, pbField{num: tag >> 3, v: v})
		case 2:
			l, n := binary.Uvarint(b)
			if n <= 0 || uint64(len(b)-n) < l {
				t.Fatal("坏长度")
			}
			out = append(out, pbField{num: tag >> 3, b: b[n : n+int(l)]})
			b = b[n+int(l):]
		default:
			t.Fatalf("线类型 %d", tag&7)
		}
	}
	return out
}

func TestVideoOfferFields(t *testing.T) {
	top := readFields(t, videoOfferBlob(7, 1280, 800, 1, HEVC))
	var stream []pbField
	var bitrates []uint64
	for _, f := range top {
		switch f.num {
		case 5:
			stream = readFields(t, f.b)
		case 9:
			e := readFields(t, f.b)
			if e[0].v == 0 {
				bitrates = append(bitrates, e[1].v)
			}
		}
	}
	val := func(n uint64) uint64 {
		for _, f := range stream {
			if f.num == n && f.b == nil {
				return f.v
			}
		}
		t.Fatalf("没有 field %d", n)
		return 0
	}
	if val(4) != 1280 || val(5) != 800 || val(6) != 1 {
		t.Errorf("宽高或 tiles 不对")
	}
	want := []uint64{40e6, 75e6, 20e6, 60e6, 100e6, 6e6}
	if len(bitrates) != len(want) {
		t.Fatalf("码率 %v", bitrates)
	}
	for i := range want {
		if bitrates[i] != want[i] {
			t.Errorf("码率 %v，期望 %v", bitrates, want)
			break
		}
	}
}

func countCodecs(t *testing.T, blob []byte) (ids []uint64) {
	for _, f := range readFields(t, blob) {
		if f.num == 5 {
			for _, s := range readFields(t, f.b) {
				if s.num == 3 {
					ids = append(ids, readFields(t, s.b)[0].v)
				}
			}
		}
	}
	return
}

func TestVideoOfferCodecs(t *testing.T) {
	if ids := countCodecs(t, videoOfferBlob(7, 1280, 800, 1, HEVC)); len(ids) != 2 || ids[0] != 123 || ids[1] != 100 {
		t.Errorf("HEVC 编码 %v", ids)
	}
	if ids := countCodecs(t, videoOfferBlob(7, 1280, 800, 1, H264)); len(ids) != 1 || ids[0] != 123 {
		t.Errorf("H264 编码 %v", ids)
	}
}

func TestOfferIsBinaryPlist(t *testing.T) {
	blob := audioOfferBlob(1)
	const callID = "910BCF8F-D1D7-4EB6-B728-E1FDB02DD3B6"
	plist, err := offer(modeAudio, blob, callID)
	if err != nil {
		t.Fatal(err)
	}
	if string(plist[:8]) != "bplist00" {
		t.Fatal("头不对")
	}
	if !bytes.Equal(plist[8:17], []byte{0xd4, 1, 2, 3, 4, 5, 6, 7, 8}) {
		t.Errorf("字典标记 % x", plist[8:17])
	}
	tr := plist[len(plist)-32:]
	if !bytes.Equal(tr[:8], []byte{0, 0, 0, 0, 0, 0, 2, 1}) {
		t.Errorf("trailer % x", tr[:8])
	}
	if binary.BigEndian.Uint64(tr[8:]) != 9 {
		t.Error("对象数不是 9")
	}
	if binary.BigEndian.Uint64(tr[16:]) != 0 {
		t.Error("顶层对象不是 0")
	}
	table := int(binary.BigEndian.Uint64(tr[24:]))
	var off [9]int
	for i := range off {
		off[i] = int(binary.BigEndian.Uint16(plist[table+2*i:]))
	}
	if off[0] != 8 {
		t.Errorf("字典偏移 %d", off[0])
	}
	keys := []string{
		"avcMediaStreamOptionRemoteEndpointInfo",
		"avcMediaStreamNegotiatorMode",
		"avcMediaStreamNegotiatorMediaBlob",
		"avcMediaStreamOptionCallID",
	}
	for i, k := range keys {
		at := off[1+i]
		if !bytes.Equal(plist[at:at+3], []byte{0x5f, 0x10, byte(len(k))}) || string(plist[at+3:at+3+len(k)]) != k {
			t.Errorf("键 %d 不对", i)
		}
	}
	if !bytes.Equal(plist[off[6]:off[6]+2], []byte{0x10, modeAudio}) {
		t.Error("mode 值不对")
	}
	if !bytes.Equal(plist[off[8]:off[8]+3], []byte{0x5f, 0x10, 36}) || string(plist[off[8]+3:off[8]+39]) != callID {
		t.Error("call id 不对")
	}
	// blob 项：0x4f 0x11 u16 长度 + zlib 数据（长度 >= 256）或更短形式
	at := off[7]
	var data []byte
	switch {
	case plist[at] == 0x4f && plist[at+1] == 0x10:
		n := int(plist[at+2])
		data = plist[at+3 : at+3+n]
	case plist[at] == 0x4f && plist[at+1] == 0x11:
		n := int(binary.BigEndian.Uint16(plist[at+2:]))
		data = plist[at+4 : at+4+n]
	default:
		t.Fatalf("blob 标记 % x", plist[at:at+2])
	}
	zr, err := zlib.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(zr)
	if err != nil || !bytes.Equal(got, blob) {
		t.Errorf("解压后与原 blob 不一致: %v", err)
	}
}

func TestStripRows(t *testing.T) {
	for h, want := range map[uint16]int{800: 208, 900: 240, 1000: 256, 1080: 272, 834: 208, 1730: 432} {
		if got := StripRows(h); got != want {
			t.Errorf("StripRows(%d)=%d，期望 %d", h, got, want)
		}
	}
}
