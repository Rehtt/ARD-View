package session

import (
	"bytes"
	"strings"
	"testing"
)

// 虚拟显示器会话只需要 Mac 接受 0x1d。
func virtualCommands() [16]byte {
	var c [16]byte
	c[3] = 0x04
	return c
}

func TestVirtualDisplayRejected(t *testing.T) {
	var none [16]byte
	_, err := startPairOpts(t, 100, 80, 0, none, plainMidOK(), Options{Adaptive: true, VirtualDisplay: true}, func(m *fakeMac) {})
	if err == nil || !strings.Contains(err.Error(), "不支持虚拟显示器") {
		t.Fatalf("期望不支持虚拟显示器，得到 %v", err)
	}
	_, err = StartWith(nil, [16]byte{}, Options{HighPerformance: true, VirtualDisplay: true})
	if err == nil || !strings.Contains(err.Error(), "VirtualDisplay") {
		t.Fatalf("HighPerformance 与 VirtualDisplay 同时为真应返回错误，得到 %v", err)
	}
}

// 记录层里的顺序：开场 0x1d（非 dynamic）→ SetPixelFormat → SetEncodings（Adaptive 列表），
// 第一个布局后照常 arm，不发 SetServerScaling（0x0b）。
func TestVirtualDisplayWireOrder(t *testing.T) {
	sess, err := startPairOpts(t, 100, 80, 0, virtualCommands(), plainMidOK(), Options{Adaptive: true, VirtualDisplay: true}, func(m *fakeMac) {
		first := m.readN(m.rd, 0x134)
		if first[0] != 0x1d || first[2] != 0x01 || first[3] != 0x30 {
			t.Errorf("0x1d 头不符：% x", first[:4])
		}
		if !bytes.Equal(first[0x0c+0x7a:0x0c+0x7e], []byte{0, 0, 0, 0}) {
			t.Errorf("开场配置 display_flags 应为 0")
		}
		m.expect(m.rd, "SetPixelFormat", []byte{0, 0, 0, 0, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0})
		m.expect(m.rd, "SetEncodings", cat([]byte{2, 0, 0, 12},
			u32(0), u32(1100), u32(1101), u32(1103), u32(1104), u32(1105), u32(1107), u32(1109),
			[]byte{0xff, 0xff, 0xff, 0x21, 0xff, 0xff, 0xff, 0x20}, []byte{0, 0, 0x03, 0xf3, 0, 0, 0, 6}))

		m.send(fbUpdate(1, layoutRect(960, 540, 1920, 1080)))
		// 标准 arm：间隔 0 的整屏 AutoFrameBufferUpdate，加整屏非增量请求。
		m.expect(m.rd, "AutoFrameBufferUpdate", []byte{9, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0x07, 0x80, 0x04, 0x38})
		m.expect(m.rd, "FramebufferUpdateRequest", []byte{3, 0, 0, 0, 0, 0, 0x07, 0x80, 0x04, 0x38})
	})
	if err != nil {
		t.Fatal(err)
	}
	if u := mustUpdate(t, sess); u.Layout == nil || !u.Resized {
		t.Fatalf("布局更新不符：%+v", u)
	}
}

func TestSendDisplayConfigurationVirtual(t *testing.T) {
	msg := []byte{0x1d, 0, 0, 2, 9, 9}
	got := make(chan []byte, 1)
	sess, err := startPairOpts(t, 100, 80, 0, virtualCommands(), plainMidOK(), Options{Adaptive: true, VirtualDisplay: true}, func(m *fakeMac) {
		m.readN(m.rd, 0x134+20+4+48)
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
