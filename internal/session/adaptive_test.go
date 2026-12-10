package session

import (
	"bytes"
	"image/color"
	"strings"
	"testing"
)

// 手写的 0x3f3 完整更新正文：类型 0，精度 3、5，数据流偏移（3 字节），命令流，数据流。
// 命令流第一位被跳过；每条命令是 3 位命令号加重复计数（"0" 表示 1 个瓦片）；
// 命令流和数据流各以标记 0x6d 结束。白色和复制命令不读数据流。
func bodyFull(commandBits string) []byte {
	cmd := packBits(commandBits + "01101101")
	offset := 6 + len(cmd)
	body := []byte{0, 3, 5, byte(offset >> 16), byte(offset >> 8), byte(offset)}
	body = append(body, cmd...)
	return append(body, 0x6d) // 数据流：只有标记
}

// packBits 把由 0、1 组成的字符串（忽略空格）按高位优先打包，末尾补 0。
func packBits(text string) []byte {
	var out []byte
	var cur byte
	n := 0
	for _, c := range text {
		if c == ' ' {
			continue
		}
		cur <<= 1
		if c == '1' {
			cur |= 1
		}
		if n++; n == 8 {
			out, cur, n = append(out, cur), 0, 0
		}
	}
	if n > 0 {
		out = append(out, cur<<(8-n))
	}
	return out
}

func tablesBody() []byte { return append([]byte{2}, bytes.Repeat([]byte{1}, 128)...) }

func adaptiveRect(x, y, w, h int, body []byte) []byte {
	return cat(rectHdr(x, y, w, h, 0x3f3), u32(uint32(len(body))), body)
}

func adaptiveSession(t *testing.T, w, h, encCount int, script func(m *fakeMac)) *Session {
	t.Helper()
	var commands [16]byte
	commands[3] = 0x04
	sess, err := startPairOpts(t, w, h, 0, commands, nil, Options{Adaptive: true}, func(m *fakeMac) {
		m.readN(m.rd, 20+4+4*encCount)
		script(m)
	})
	if err != nil {
		t.Fatal(err)
	}
	return sess
}

func TestSetEncodingsBytes(t *testing.T) {
	base := []byte{2, 0, 0, 11,
		0, 0, 0, 0, 0, 0, 4, 76, 0, 0, 4, 77, 0, 0, 4, 79, 0, 0, 4, 80, 0, 0, 4, 81,
		0, 0, 4, 83, 0, 0, 4, 85, 0xff, 0xff, 0xff, 0x21, 0xff, 0xff, 0xff, 0x20, 0, 0, 0, 6}
	if got := buildSetEncodings(false); !bytes.Equal(got, base) {
		t.Fatalf("非 Adaptive\n得到 %x\n期望 %x", got, base)
	}
	want := cat([]byte{2, 0, 0, 12}, base[4:len(base)-4], []byte{0, 0, 0x03, 0xf3, 0, 0, 0, 6})
	if got := buildSetEncodings(true); !bytes.Equal(got, want) {
		t.Fatalf("Adaptive\n得到 %x\n期望 %x", got, want)
	}
}

func TestAdaptiveSetEncodingsOnWire(t *testing.T) {
	var commands [16]byte
	want := cat([]byte{2, 0, 0, 12},
		u32(0), u32(1100), u32(1101), u32(1103), u32(1104), u32(1105), u32(1107), u32(1109),
		[]byte{0xff, 0xff, 0xff, 0x21, 0xff, 0xff, 0xff, 0x20}, []byte{0, 0, 0x03, 0xf3, 0, 0, 0, 6})
	_, err := startPairOpts(t, 8, 8, 0, commands, nil, Options{Adaptive: true}, func(m *fakeMac) {
		m.readN(m.rd, 20)
		m.expect(m.rd, "SetEncodings", want)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAdaptiveTablesAndWhiteTile(t *testing.T) {
	sess := adaptiveSession(t, 16, 16, 12, func(m *fakeMac) {
		m.send(fbUpdate(1, adaptiveRect(0, 0, 0, 0, tablesBody())))
		// 命令流：跳过位 0，命令 0（白色），重复位 0。
		m.send(fbUpdate(1, adaptiveRect(0, 0, 8, 8, bodyFull("0 000 0"))))
	})
	if u := mustUpdate(t, sess); len(u.Rects) != 0 {
		t.Fatalf("量化表不应产生矩形：%v", u.Rects)
	}
	u := mustUpdate(t, sess)
	if len(u.Rects) != 1 || u.Rects[0].String() != "(0,0)-(8,8)" {
		t.Fatalf("矩形 %v", u.Rects)
	}
	fb := sess.Framebuffer()
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			want := color.RGBA{0, 0, 0, 255}
			if x < 8 && y < 8 {
				want = color.RGBA{255, 255, 255, 255}
			}
			if got := fb.RGBAAt(x, y); got != want {
				t.Fatalf("(%d,%d) = %v，期望 %v", x, y, got, want)
			}
		}
	}
}

func TestAdaptiveSharesFramebufferWithRaw(t *testing.T) {
	// Raw 把 (0,0) 的 8×8 涂成线上 B=1,G=2,R=3，即 RGB(3,2,1)。
	raw := bytes.Repeat([]byte{1, 2, 3, 0}, 64)
	sess := adaptiveSession(t, 16, 8, 12, func(m *fakeMac) {
		m.send(fbUpdate(1, adaptiveRect(0, 0, 0, 0, tablesBody())))
		m.send(fbUpdate(1, rawRect(0, 0, 8, 8, raw)))
		// 两个瓦片：第一个命令 7（缓存为空，保持原样），第二个命令 1（复制前一个瓦片）。
		m.send(fbUpdate(1, adaptiveRect(0, 0, 16, 8, bodyFull("0 111 0 001 0"))))
	})
	mustUpdate(t, sess)
	mustUpdate(t, sess)
	mustUpdate(t, sess)
	fb := sess.Framebuffer()
	for _, x := range []int{0, 7, 8, 15} {
		if got, want := fb.RGBAAt(x, 3), (color.RGBA{3, 2, 1, 255}); got != want {
			t.Fatalf("x=%d: %v，期望 %v", x, got, want)
		}
	}
}

func TestAdaptiveResizeKeepsTables(t *testing.T) {
	sess := adaptiveSession(t, 16, 8, 12, func(m *fakeMac) {
		m.send(fbUpdate(1, adaptiveRect(0, 0, 0, 0, tablesBody())))
		m.send(fbUpdate(1, layoutRect(8, 8, 8, 16)))
		m.expect(m.rd, "AutoFrameBufferUpdate", []byte{9, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 8, 0, 16})
		m.expect(m.rd, "FramebufferUpdateRequest", []byte{3, 0, 0, 0, 0, 0, 0, 8, 0, 16})
		m.send(fbUpdate(1, adaptiveRect(0, 8, 8, 8, bodyFull("0 000 0"))))
	})
	mustUpdate(t, sess)
	u := mustUpdate(t, sess)
	if !u.Resized {
		t.Fatal("期望 Resized")
	}
	if b := sess.Framebuffer().Bounds(); b.Dx() != 8 || b.Dy() != 16 {
		t.Fatalf("帧缓冲 %v", b)
	}
	u = mustUpdate(t, sess)
	if len(u.Rects) != 1 {
		t.Fatalf("矩形 %v", u.Rects)
	}
	if got := sess.Framebuffer().RGBAAt(3, 12); got != (color.RGBA{255, 255, 255, 255}) {
		t.Fatalf("像素 %v", got)
	}
	if got := sess.Framebuffer().RGBAAt(3, 3); got != (color.RGBA{0, 0, 0, 255}) {
		t.Fatalf("像素 %v", got)
	}
}

func TestAdaptiveErrors(t *testing.T) {
	cases := []struct {
		name     string
		adaptive bool
		msg      []byte
		want     string
	}{
		{"非 Adaptive 会话", false, fbUpdate(1, adaptiveRect(0, 0, 0, 0, tablesBody())), "未知矩形编码"},
		{"长度超上限", true, fbUpdate(1, cat(rectHdr(0, 0, 8, 8, 0x3f3), u32(maxAdaptiveBody+1))), "超过上限"},
		{"没有量化表", true, fbUpdate(1, adaptiveRect(0, 0, 8, 8, bodyFull("0 000 0"))), "解码 Adaptive"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var commands [16]byte
			sess, err := startPairOpts(t, 16, 16, 0, commands, nil, Options{Adaptive: tc.adaptive}, func(m *fakeMac) {
				m.readN(m.rd, 20+4+4*11)
				if tc.adaptive {
					m.readN(m.rd, 4)
				}
				m.send(tc.msg)
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = sess.ReadUpdate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误 %v，期望包含 %q", err, tc.want)
			}
		})
	}
}
