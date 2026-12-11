package session

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Rehtt/ard-view/internal/hpmedia"
)

// hpCommands 是同时接受 0x1c 和 0x1d 的命令位图。
func hpCommands() [16]byte {
	var c [16]byte
	c[3] = 0x08 | 0x04
	return c
}

// mediaRect 构造一个 1010 矩形。
func mediaRect(body []byte) []byte {
	return cat(rectHdr(0, 0, 0, 0, 1010), u16(len(body)), body)
}

// portsBody 是消息 1：音频、视频端口，第二路未启用。
func portsBody(audio, video int) []byte {
	b := make([]byte, 36)
	copy(b, u16(1))
	copy(b[8:], u16(audio))
	copy(b[10:], u32(1))
	copy(b[14:], u16(video))
	copy(b[16:], u32(1))
	return b
}

// errorBody 是消息 3：错误码 5 / 7。
func errorBody() []byte {
	b := make([]byte, 16)
	copy(b, u16(3))
	copy(b[8:], u32(5))
	copy(b[12:], u32(7))
	return b
}

func TestHighPerformanceRejected(t *testing.T) {
	var onlyD [16]byte
	onlyD[3] = 0x04 // 只有 0x1d
	_, err := startPairOpts(t, 100, 80, 0, onlyD, plainMidOK(), Options{HighPerformance: true}, func(m *fakeMac) {})
	if err == nil || !strings.Contains(err.Error(), "不支持高性能模式") {
		t.Fatalf("期望不支持高性能模式，得到 %v", err)
	}
	var onlyC [16]byte
	onlyC[3] = 0x08 // 只有 0x1c
	_, err = startPairOpts(t, 100, 80, 0, onlyC, plainMidOK(), Options{HighPerformance: true}, func(m *fakeMac) {})
	if err == nil || !strings.Contains(err.Error(), "不支持高性能模式") {
		t.Fatalf("期望不支持高性能模式，得到 %v", err)
	}
	_, err = StartWith(nil, [16]byte{}, Options{HighPerformance: true, Adaptive: true})
	if err == nil {
		t.Fatal("HighPerformance 与 Adaptive 同时为真应返回错误")
	}
}

// 期望的开场 0x1d：长度 0x0c+0x9c+5*0x1c = 0x134，正文 0x168，dynamic=0。
func TestHighPerformanceWireOrder(t *testing.T) {
	sess, err := startPairOpts(t, 100, 80, 0, hpCommands(), plainMidOK(), Options{HighPerformance: true}, func(m *fakeMac) {
		first := m.readN(m.rd, 0x134)
		if first[0] != 0x1d || first[2] != 0x01 || first[3] != 0x30 {
			t.Errorf("0x1d 头不符：% x", first[:4])
		}
		if !bytes.Equal(first[0x0c+0x7a:0x0c+0x7e], []byte{0, 0, 0, 0}) {
			t.Errorf("开场配置 display_flags 应为 0")
		}
		if !bytes.Equal(first[0x0c+0x9c:0x0c+0x9c+16], cat(u32(3840), u32(2160), u32(1920), u32(1080))) {
			t.Errorf("开场模式不符")
		}
		enc := []byte{2, 0, 0, 12}
		for _, e := range []int32{1010, 0, 1100, 1101, 1103, 1104, 1105, 1107, 1109, -223, -224, 6} {
			enc = append(enc, u32(uint32(e))...)
		}
		m.expect(m.rd, "SetEncodings", enc)

		m.send(fbUpdate(1, layoutRect(960, 540, 1920, 1080)))
		m.expect(m.rd, "SetPixelFormat", []byte{0, 0, 0, 0, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0})
		m.expect(m.rd, "AutoFrameBufferUpdate", []byte{9, 0, 0, 1, 0x00, 0x0f, 0x42, 0x40, 0, 0, 0, 0, 0, 1, 0, 1})
		m.expect(m.rd, "FramebufferUpdateRequest", []byte{3, 1, 0, 0, 0, 0, 0, 1, 0, 1})
		// 重发 SetEncodings 应与第一次相同。
		m.expect(m.rd, "SetEncodings 重发", enc)
	})
	if err != nil {
		t.Fatal(err)
	}
	u := mustUpdate(t, sess)
	if u.Layout == nil || !u.Resized {
		t.Fatalf("布局更新不符：%+v", u)
	}
	if b := sess.Framebuffer().Bounds(); b.Dx() != 1920 || b.Dy() != 1080 {
		t.Fatalf("帧缓冲 %v", b)
	}
	if err := sess.ResendEncodings(); err != nil {
		t.Fatal(err)
	}
}

func TestHighPerformanceMediaRects(t *testing.T) {
	sess, err := startPairOpts(t, 100, 80, 0, hpCommands(), plainMidOK(), Options{HighPerformance: true}, func(m *fakeMac) {
		m.readN(m.rd, 0x134+4+48)
		m.send(fbUpdate(2, mediaRect(portsBody(5900, 5901)), mediaRect(errorBody())))
		m.send(fbUpdate(1, mediaRect(make([]byte, 4))))
	})
	if err != nil {
		t.Fatal(err)
	}
	u := mustUpdate(t, sess)
	if len(u.Media) != 2 {
		t.Fatalf("Media 数量 %d", len(u.Media))
	}
	if r := u.Media[0]; r.Kind != hpmedia.ReplyPorts || r.AudioPort != 5900 || r.VideoPort != 5901 {
		t.Fatalf("消息 1：%+v", r)
	}
	if r := u.Media[1]; r.Kind != hpmedia.ReplyError || r.ErrKind != 5 || r.ErrSub != 7 {
		t.Fatalf("消息 3：%+v", r)
	}
	// 正文不足 8 字节：解析失败。长度字段是 u16，最大 65535，本身不会超过 64 KiB。
	if _, err := sess.ReadUpdate(); err == nil || !strings.Contains(err.Error(), "没有头") {
		t.Fatalf("期望解析失败，得到 %v", err)
	}
}

func TestHighPerformanceSkipsPictures(t *testing.T) {
	sess, err := startPairOpts(t, 8, 8, 0, hpCommands(), plainMidOK(), Options{HighPerformance: true}, func(m *fakeMac) {
		m.readN(m.rd, 0x134+4+48)
		zl := cat(rectHdr(0, 0, 4, 4, 6), u32(3), []byte{1, 2, 3})
		zr := cat(rectHdr(0, 0, 4, 4, 16), u32(2), []byte{9, 9})
		raw := rawRect(0, 0, 2, 2, pixels(2, 2, 1))
		m.send(fbUpdate(4, zl, zr, raw, mediaRect(portsBody(1, 2))))
	})
	if err != nil {
		t.Fatal(err)
	}
	u := mustUpdate(t, sess)
	if len(u.Media) != 1 || u.Media[0].VideoPort != 2 || len(u.Rects) != 0 {
		t.Fatalf("更新不符：%+v", u)
	}
	for _, p := range sess.Framebuffer().Pix {
		if p != 0 {
			t.Fatal("帧缓冲应保持为零")
		}
	}
}

func TestSendDisplayConfiguration(t *testing.T) {
	msg := []byte{0x1d, 0, 0, 2, 9, 9}
	got := make(chan []byte, 1)
	sess, err := startPairOpts(t, 100, 80, 0, hpCommands(), plainMidOK(), Options{HighPerformance: true}, func(m *fakeMac) {
		m.readN(m.rd, 0x134+4+48)
		got <- m.readN(m.rd, len(msg))
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.SendDisplayConfiguration(msg); err != nil {
		t.Fatal(err)
	}
	if b := <-got; !bytes.Equal(b, msg) {
		t.Fatalf("线上的字节不符：% x", b)
	}
}

func TestSendDisplayConfigurationRejected(t *testing.T) {
	if err := (&Session{}).SendDisplayConfiguration([]byte{0x1d}); err == nil {
		t.Fatal("标准会话应拒绝发送 0x1d")
	}
}
