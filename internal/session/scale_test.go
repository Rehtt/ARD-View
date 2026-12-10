package session

import (
	"bufio"
	"bytes"
	"image"
	"io"
	"math"
	"testing"

	"github.com/rehtt/ard/internal/record"
)

type testDisplay struct {
	id    uint32
	scale float64
}

func f64(v float64) []byte {
	return cat(u32(uint32(math.Float64bits(v)>>32)), u32(uint32(math.Float64bits(v))))
}

// layoutBody 构造带指定显示器记录的布局正文（含 u16 长度前缀）。
func layoutBody(pxw, pxh int, current uint32, displays ...testDisplay) []byte {
	body := cat(u16(5), u16(pxw), u16(pxh), u16(pxw), u16(pxh), u32(current), u32(0x0c), u16(len(displays)))
	for _, d := range displays {
		rec := cat(f64(2), f64(d.scale), u32(d.id), make([]byte, 0x38-0x14))
		body = cat(body, rec)
	}
	return cat(u16(len(body)), body)
}

// layoutRectWith 是带记录内容的布局矩形。
func layoutRectWith(pxw, pxh int, current uint32, displays ...testDisplay) []byte {
	return cat(rectHdr(0, 0, 0, 0, 1105), layoutBody(pxw, pxh, current, displays...))
}

func parseLayout(t *testing.T, raw []byte) *Layout {
	t.Helper()
	s := &Session{br: bufio.NewReader(bytes.NewReader(raw)), fb: image.NewRGBA(image.Rect(0, 0, 10, 10))}
	var u Update
	if err := s.readLayout(&u); err != nil {
		t.Fatal(err)
	}
	return u.Layout
}

func TestLayoutScale(t *testing.T) {
	two := []testDisplay{{3, 1}, {9, 0.5}}
	for _, tc := range []struct {
		name    string
		current uint32
		disp    []testDisplay
		want    float64
	}{
		{"按 id 取第二条", 9, two, 0.5},
		{"全部显示器取第一条", 0xffffffff, two, 1},
		{"全部显示器取第一条 0.75", 0xffffffff, []testDisplay{{3, 0.75}, {9, 0.5}}, 0.75},
		{"找不到 id 取第一条", 77, []testDisplay{{3, 0.25}, {9, 0.5}}, 0.25},
		{"系数 0", 3, []testDisplay{{3, 0}}, 1},
		{"系数 2", 3, []testDisplay{{3, 2}}, 1},
		{"系数 NaN", 3, []testDisplay{{3, math.NaN()}}, 1},
		{"系数 Inf", 3, []testDisplay{{3, math.Inf(1)}}, 1},
		{"系数负数", 3, []testDisplay{{3, -0.5}}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := parseLayout(t, layoutBody(10, 10, tc.current, tc.disp...))
			if l.Scale != tc.want {
				t.Fatalf("Scale = %v，期望 %v", l.Scale, tc.want)
			}
		})
	}
}

func scaleCommands() [16]byte {
	var c [16]byte
	c[1] = 0x80 // 0x08
	c[2] = 0x01 // 0x17
	return c
}

func TestSetServerScalingWire(t *testing.T) {
	for _, tc := range []struct {
		factor float64
		want   []byte
	}{
		{0.5, []byte{0x08, 0, 0x3f, 0xe0, 0, 0, 0, 0, 0, 0}},
		{0.75, []byte{0x08, 0, 0x3f, 0xe8, 0, 0, 0, 0, 0, 0}},
		{1, []byte{0x08, 0, 0x3f, 0xf0, 0, 0, 0, 0, 0, 0}},
	} {
		sess, err := startPairCommands(t, 10, 10, 0, scaleCommands(), nil, func(m *fakeMac) {
			m.readN(m.rd, 20+4+44)
			m.expect(m.rd, "SetServerScaling", tc.want)
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := sess.SetServerScaling(tc.factor); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSetServerScalingRejects(t *testing.T) {
	key := []byte{0x04, 1, 0, 0, 0, 0, 0, 0x41}
	for _, tc := range []struct {
		name     string
		commands [16]byte
		factor   float64
	}{
		{"0", scaleCommands(), 0},
		{"负数", scaleCommands(), -0.1},
		{"大于 1", scaleCommands(), 1.01},
		{"NaN", scaleCommands(), math.NaN()},
		{"Inf", scaleCommands(), math.Inf(1)},
		{"Mac 不接受", [16]byte{}, 0.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess, err := startPairCommands(t, 10, 10, 0, tc.commands, nil, func(m *fakeMac) {
				m.readN(m.rd, 20+4+44)
				m.expect(m.rd, "第一条消息", key)
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := sess.SetServerScaling(tc.factor); err == nil {
				t.Fatal("期望返回错误")
			}
			if err := sess.SendKey(0x41, true); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// scaledPair 让会话收到一个带系数的布局（帧缓冲变为 pxw×pxh），然后运行 send，假 Mac 期望收到 want。
func scaledPair(t *testing.T, pxw, pxh int, scale float64, want []byte, send func(s *Session) error) {
	t.Helper()
	sess, err := startPairCommands(t, 10, 10, 0, scaleCommands(), nil, func(m *fakeMac) {
		m.readN(m.rd, 20+4+44)
		m.send(fbUpdate(1, layoutRectWith(pxw, pxh, 5, testDisplay{5, scale})))
		m.readN(m.rd, 16+10)
		m.expect(m.rd, "指针消息", want)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sess.ReadUpdate(); err != nil {
		t.Fatal(err)
	}
	if err := send(sess); err != nil {
		t.Fatal(err)
	}
}

func scrollMsg(x, y uint16) []byte {
	msg := make([]byte, 58)
	copy(msg, []byte{0x17, 0, 0, 54, 0, 1, 0, 11})
	msg[53] = 2
	msg[54], msg[55], msg[56], msg[57] = byte(x>>8), byte(x), byte(y>>8), byte(y)
	return msg
}

func TestScaledPointer(t *testing.T) {
	for _, tc := range []struct {
		name         string
		pxw, pxh     int
		scale        float64
		x, y         int
		wantX, wantY uint16
	}{
		{"0.5", 100, 100, 0.5, 10, 21, 20, 42},
		{"0.64 四舍五入", 100, 100, 0.64, 7, 7, 11, 11},
		{"系数 1", 100, 100, 1, 10, 21, 10, 21},
		{"夹到 65535", 100, 100, 0.001, 99, 50, 65535, 50000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scaledPair(t, tc.pxw, tc.pxh, tc.scale,
				[]byte{0x05, 0x01, byte(tc.wantX >> 8), byte(tc.wantX), byte(tc.wantY >> 8), byte(tc.wantY)},
				func(s *Session) error { return s.SendPointer(ButtonLeft, tc.x, tc.y) })
			scaledPair(t, tc.pxw, tc.pxh, tc.scale, scrollMsg(tc.wantX, tc.wantY),
				func(s *Session) error { return s.SendScroll(0, 0, tc.x, tc.y) })
		})
	}
}

func TestScaledPointerChecksCurrentFramebuffer(t *testing.T) {
	s := &Session{fb: image.NewRGBA(image.Rect(0, 0, 10, 10)), w: record.NewWriter(io.Discard, testKey, testIV)}
	s.scaleBits.Store(math.Float64bits(0.5))
	if err := s.SendPointer(0, 10, 0); err == nil {
		t.Fatal("坐标超出当前帧缓冲应报错")
	}
}
