package hpmedia

import (
	"bytes"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/pion/rtp"
	"github.com/pion/srtp/v3"
)

func testMaster() (m [46]byte) {
	for i := range m {
		m[i] = byte(i)
	}
	return
}

const vectorPacket = "80e412340a0b0c0dcafebabe610005049285d9955b8928769900c5323d679c04bbccbf"

func TestReceiverIndependentVector(t *testing.T) {
	m := testMaster()
	r, _ := NewReceiver(m)
	pkt := unhex(t, vectorPacket)
	h, pl, err := r.RTP(pkt)
	if err != nil {
		t.Fatal(err)
	}
	want := RTPHeader{PayloadType: 100, Marker: true, Sequence: 0x1234, Timestamp: 0x0a0b0c0d, SSRC: 0xcafebabe}
	if h != want {
		t.Fatalf("header %+v", h)
	}
	if string(pl) != "\x02\x01hello, hevc" {
		t.Fatalf("payload %q", pl)
	}
	forged := unhex(t, vectorPacket)
	forged[14] ^= 1
	r2, _ := NewReceiver(m)
	if _, _, err := r2.RTP(forged); !errors.Is(err, ErrForged) {
		t.Fatal(err)
	}
	r3, _ := NewReceiver([46]byte{7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7})
	if _, _, err := r3.RTP(unhex(t, vectorPacket)); !errors.Is(err, ErrForged) {
		t.Fatal(err)
	}
}

func TestSenderVectors(t *testing.T) {
	s, _ := NewSender(testMaster())
	got, err := s.RTCP(PLI(0x01020304, 0xcafebabe))
	if err != nil || !bytes.Equal(got, unhex(t, "81ce00020102030456a0870b8000000085553297faec4eb2d978")) {
		t.Fatalf("%x %v", got, err)
	}
	got, err = s.RTCP(ReceiverReport(0x01020304))
	if err != nil || !bytes.Equal(got, unhex(t, "80c900010102030480000001bcb6f8d4262f3495b496")) {
		t.Fatalf("%x %v", got, err)
	}
}

func TestRTCPAuthenticate(t *testing.T) {
	m := testMaster()
	s, _ := NewSender(m)
	r, _ := NewReceiver(m)
	p, _ := s.RTCP(ReceiverReport(0x01020304))
	if typ, err := r.RTCP(p); err != nil || typ != 201 {
		t.Fatal(typ, err)
	}
	if _, err := r.RTCP(p); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	p2, _ := s.RTCP(ReceiverReport(0x01020304))
	p2[10] ^= 1
	if _, err := r.RTCP(p2); !errors.Is(err, ErrForged) {
		t.Fatal(err)
	}
}

// 测试用的 pion 加密端。
type enc struct{ ctx *srtp.Context }

func newEnc(t *testing.T) *enc {
	m := testMaster()
	c, err := srtp.CreateContext(m[:32], m[32:], srtp.ProtectionProfileAes256CmHmacSha1_80)
	if err != nil {
		t.Fatal(err)
	}
	return &enc{c}
}

func mustMarshal(t *testing.T, h *rtp.Header) []byte {
	b, err := h.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (e *enc) pkt(t *testing.T, ssrc uint32, seq uint16, ext bool, profile uint16, payload string) []byte {
	h := &rtp.Header{Version: 2, PayloadType: 100, SequenceNumber: seq, SSRC: ssrc}
	if ext {
		h.Extension = true
		h.ExtensionProfile = profile
		h.Extensions = []rtp.Extension{}
		_ = h.SetExtension(1, []byte{1, 2, 3})
	}
	out, err := e.ctx.EncryptRTP(nil, append(mustMarshal(t, h), payload...), nil)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReplayAndStraggler(t *testing.T) {
	e := newEnc(t)
	r, _ := NewReceiver(testMaster())
	p10, p11 := e.pkt(t, 1, 10, false, 0, "a"), e.pkt(t, 1, 11, false, 0, "b")
	if _, _, err := r.RTP(p10); err != nil {
		t.Fatal(err)
	}
	if _, pl, err := r.RTP(p11); err != nil || string(pl) != "b" {
		t.Fatal(err)
	}
	if _, _, err := r.RTP(p11); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	r2, _ := NewReceiver(testMaster())
	_, _, _ = r2.RTP(p11)
	if _, _, err := r2.RTP(p10); !errors.Is(err, ErrStale) {
		t.Fatal("straggler", err)
	}
}

func TestMultiSSRC(t *testing.T) {
	e := newEnc(t)
	r, _ := NewReceiver(testMaster())
	for i := 0; i < 4; i++ {
		for _, ssrc := range []uint32{1, 2} {
			if h, _, err := r.RTP(e.pkt(t, ssrc, uint16(100+i), false, 0, "x")); err != nil || h.SSRC != ssrc {
				t.Fatal(ssrc, i, err)
			}
		}
	}
}

func TestROC(t *testing.T) {
	e := newEnc(t)
	r, _ := NewReceiver(testMaster())
	for _, seq := range []uint16{0xfffd, 0xfffe, 0xffff, 0, 1, 2} {
		if _, pl, err := r.RTP(e.pkt(t, 1, seq, false, 0, "roc")); err != nil || string(pl) != "roc" {
			t.Fatal(seq, err)
		}
	}
	// 翻转后落后的包（翻转前的序号）被拒。
	if _, _, err := r.RTP(e.pkt(t, 1, 0xfff0, false, 0, "old")); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
}

func TestRefreshBit(t *testing.T) {
	for _, c := range []struct {
		profile uint16
		want    bool
	}{{0x9321, true}, {0x9301, false}, {0xbede, false}} {
		e := newEnc(t)
		r, _ := NewReceiver(testMaster())
		h, pl, err := r.RTP(e.pkt(t, 1, 1, true, c.profile, "p"))
		if err != nil || h.Refresh != c.want || string(pl) != "p" {
			t.Fatalf("%#x: %+v %q %v", c.profile, h, pl, err)
		}
	}
}

func TestIsRTCPAndRTCPError(t *testing.T) {
	for _, c := range []struct {
		d    []byte
		want bool
	}{{[]byte{0x80, 200}, true}, {[]byte{0x80, 207}, true}, {[]byte{0x80, 100}, false}, {[]byte{0x80, 228}, false}, {[]byte{0x80}, false}} {
		if IsRTCP(c.d) != c.want {
			t.Fatalf("%x", c.d)
		}
	}
	r, _ := NewReceiver(testMaster())
	if _, _, err := r.RTP(unhex(t, "80c90001010203040000000000000000000000")); !errors.Is(err, ErrRTCP) {
		t.Fatal(err)
	}
	if _, _, err := r.RTP(bytes.Repeat([]byte{0x40}, 30)); !errors.Is(err, ErrNotRTP) {
		t.Fatal(err)
	}
}

func TestRTCPBuilders(t *testing.T) {
	cases := []struct {
		got  []byte
		want string
	}{
		{ReceiverReport(0x01020304), "80c9000101020304"},
		{PLI(0x01020304, 0xcafebabe), "81ce000201020304cafebabe"},
		{ReferenceAck(0x01020304, 0x0a0b0c0d), "80cc00030102030400000005" + "0a0b0c0d"},
		{Refresh(0x01020304, 0xcafebabe, 1920, 1080), "82ce000301020304cafebabe07800438"},
	}
	for i, c := range cases {
		if hex.EncodeToString(c.got) != c.want {
			t.Fatalf("%d: %x", i, c.got)
		}
	}
}
