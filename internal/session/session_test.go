package session

import (
	"bytes"
	"compress/zlib"
	"crypto/aes"
	"encoding/binary"
	"image"
	"io"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Rehtt/ard-view/internal/record"
)

var (
	testWrapKey = [16]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	testKey     = [16]byte{0xa0, 0xa1, 0xa2, 0xa3, 0xa4, 0xa5, 0xa6, 0xa7, 0xa8, 0xa9, 0xaa, 0xab, 0xac, 0xad, 0xae, 0xaf}
	testIV      = [16]byte{0xb0, 0xb1, 0xb2, 0xb3, 0xb4, 0xb5, 0xb6, 0xb7, 0xb8, 0xb9, 0xba, 0xbb, 0xbc, 0xbd, 0xbe, 0xbf}
)

func u16(v int) []byte    { return binary.BigEndian.AppendUint16(nil, uint16(v)) }
func u32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

// serverInit 构造扩展 ServerInit。
func serverInit(w, h int, flags uint32, commands [16]byte, name string) []byte {
	field := cat([]byte{0, 0}, u32(flags), commands[:], []byte(name))
	return cat(u16(w), u16(h), make([]byte, 16), u32(uint32(len(field))), field)
}

func rectHdr(x, y, w, h int, enc int32) []byte {
	return cat(u16(x), u16(y), u16(w), u16(h), u32(uint32(enc)))
}

func fbUpdate(count int, rects ...[]byte) []byte {
	return cat([]byte{0, 0}, u16(count), cat(rects...))
}

func rawRect(x, y, w, h int, bgrx []byte) []byte {
	return cat(rectHdr(x, y, w, h, 0), bgrx)
}

func zlibRect(x, y, w, h int, comp []byte) []byte {
	return cat(rectHdr(x, y, w, h, 6), u32(uint32(len(comp))), comp)
}

func layoutRect(pw, ph, pxw, pxh int) []byte {
	body := cat(u16(5), u16(pw), u16(ph), u16(pxw), u16(pxh), u32(7), u32(0x0c), u16(1), make([]byte, 0x38))
	return cat(rectHdr(0, 0, 0, 0, 1105), u16(len(body)), body)
}

// pixels 生成 w*h 个线上像素（B、G、R、X），按 seed 变化。
func pixels(w, h int, seed byte) []byte {
	b := make([]byte, 0, w*h*4)
	for i := 0; i < w*h; i++ {
		b = append(b, seed+byte(i), seed+byte(i)*3+1, seed+byte(i)*7+2, 0)
	}
	return b
}

func checkPixels(t *testing.T, img *image.RGBA, x, y, w, h int, wire []byte) {
	t.Helper()
	for j := 0; j < h; j++ {
		for i := 0; i < w; i++ {
			o := (j*w + i) * 4
			want := [4]byte{wire[o+2], wire[o+1], wire[o], 255}
			got := img.RGBAAt(x+i, y+j)
			if [4]byte{got.R, got.G, got.B, got.A} != want {
				t.Fatalf("像素 (%d,%d) = %v，期望 %v", x+i, y+j, got, want)
			}
		}
	}
}

type fakeMac struct {
	t    *testing.T
	conn net.Conn
	rd   *record.Reader
	wr   *record.Writer
}

func (m *fakeMac) readN(r io.Reader, n int) []byte {
	m.t.Helper()
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		m.t.Errorf("假 Mac 读取 %d 字节：%v", n, err)
		return nil
	}
	return b
}

func (m *fakeMac) expect(r io.Reader, name string, want []byte) {
	m.t.Helper()
	if got := m.readN(r, len(want)); !bytes.Equal(got, want) {
		m.t.Errorf("%s 不符\n得到 %x\n期望 %x", name, got, want)
	}
}

func (m *fakeMac) send(msg []byte) {
	m.t.Helper()
	if err := m.wr.WriteMessage(msg); err != nil {
		m.t.Errorf("假 Mac 发送：%v", err)
	}
}

func wrapRekey() []byte {
	block, _ := aes.NewCipher(testWrapKey[:])
	body := make([]byte, 36)
	copy(body[:4], u32(1))
	block.Encrypt(body[4:20], testKey[:])
	block.Encrypt(body[20:36], testIV[:])
	return cat([]byte{0}, []byte{0}, u16(1), rectHdr(0, 0, 0, 0, 1103), body)
}

// startPair 启动假 Mac 的明文阶段，返回客户端连接和假 Mac。
// script 在进入记录层后运行。
func startPair(t *testing.T, w, h int, flags uint32, plainMid []byte, script func(m *fakeMac)) (*Session, error) {
	t.Helper()
	var commands [16]byte
	commands[3] = 0x04
	return startPairCommands(t, w, h, flags, commands, plainMid, script)
}

// startPairCommands 与 startPair 相同，但可以指定 Mac 接受的客户端消息位图。
func startPairCommands(t *testing.T, w, h int, flags uint32, commands [16]byte, plainMid []byte, script func(m *fakeMac)) (*Session, error) {
	t.Helper()
	return startPairOpts(t, w, h, flags, commands, plainMid, Options{}, script)
}

// startPairOpts 与 startPairCommands 相同，但可以指定会话选项。
func startPairOpts(t *testing.T, w, h int, flags uint32, commands [16]byte, plainMid []byte, opts Options, script func(m *fakeMac)) (*Session, error) {
	t.Helper()
	c, s := net.Pipe()
	deadline := time.Now().Add(5 * time.Second)
	_ = c.SetDeadline(deadline)
	_ = s.SetDeadline(deadline)
	t.Cleanup(func() { _ = c.Close(); _ = s.Close() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		m := &fakeMac{t: t, conn: s}
		m.expect(s, "ClientInit", []byte{0x81})
		if _, err := s.Write(serverInit(w, h, flags, commands, "测试 Mac")); err != nil {
			return
		}
		if flags&0x09 != 0 || w < 1 || w > 16384 {
			return
		}
		prelude := make([]byte, 98)
		copy(prelude, []byte{0x21, 0, 0, 62, 0, 1, 0, 0, 0, 2, 0, 0, 0, 6, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 26, 0, 0, 0, 6, 0, 0, 0, 2})
		prelude[34], prelude[36], prelude[37], prelude[38], prelude[44] = 0xB0, 0x0C, 0x03, 0x90, 0x40
		copy(prelude[66:], []byte{0x0a, 0, 0, 1, 0x15, 0, 0, 1, 0, 0, 0, 0,
			0x12, 0, 0, 1, 0, 1, 0, 1, 0, 0, 0, 1, 0x12, 0, 0, 2, 0, 1, 0, 0})
		m.expect(s, "prelude", prelude)
		if _, err := s.Write(plainMid); err != nil {
			return
		}
		if _, err := s.Write(wrapRekey()); err != nil {
			return
		}
		m.rd = record.NewReader(s, testKey, testIV)
		m.wr = record.NewWriter(s, testKey, testIV)
		script(m)
	}()
	sess, err := StartWith(c, testWrapKey, opts)
	if err != nil {
		_ = c.Close()
		_ = s.Close()
	}
	t.Cleanup(func() { <-done })
	return sess, err
}

func plainMidOK() []byte {
	return cat([]byte{0x14, 0}, u16(4), []byte{0, 0, 0x01, 0x02}, []byte{0x02})
}

func TestLayoutWithoutFramebufferRequests(t *testing.T) {
	var commands [16]byte
	commands[0x22/8] = 0x80 >> (0x22 % 8)
	request, err := NewFileCopyStartFileSend("/Users/alice/report.txt")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := startPairOpts(t, 100, 80, 0, commands, plainMidOK(), Options{NoFramebufferRequests: true}, func(m *fakeMac) {
		m.expect(m.rd, "SetPixelFormat", buildSetPixelFormat())
		m.expect(m.rd, "SetEncodings", buildSetEncodings(false))
		m.send(fbUpdate(1, layoutRect(32, 16, 64, 32)))
		m.expect(m.rd, "StartFileSend", request.Marshal())
	})
	if err != nil {
		t.Fatal(err)
	}
	u, err := sess.ReadUpdate()
	if err != nil || u.Layout == nil {
		t.Fatalf("ReadUpdate = %+v, %v", u, err)
	}
	if err := sess.SendFileCopy(request); err != nil {
		t.Fatal(err)
	}
}

func TestFullFlow(t *testing.T) {
	var comp1, comp2, comp3 []byte
	var raw1, raw2, raw3 = pixels(4, 2, 10), pixels(3, 3, 50), pixels(5, 2, 90)
	{
		var buf bytes.Buffer
		zw := zlib.NewWriter(&buf)
		flush := func(p []byte) []byte {
			buf.Reset()
			_, _ = zw.Write(p)
			_ = zw.Flush()
			return append([]byte(nil), buf.Bytes()...)
		}
		comp1, comp2, comp3 = flush(raw1), flush(raw2), flush(raw3)
	}
	rawA := pixels(2, 2, 200)
	rawB := pixels(3, 1, 30)

	sess, err := startPair(t, 100, 80, 0x12, plainMidOK(), func(m *fakeMac) {
		m.expect(m.rd, "SetPixelFormat", []byte{0, 0, 0, 0, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0})
		enc := []byte{2, 0, 0, 11}
		for _, e := range []int32{0, 1100, 1101, 1103, 1104, 1105, 1107, 1109, -223, -224, 6} {
			enc = append(enc, u32(uint32(e))...)
		}
		m.expect(m.rd, "SetEncodings", enc)

		m.send(fbUpdate(1, layoutRect(32, 16, 64, 32)))
		m.expect(m.rd, "AutoFrameBufferUpdate", []byte{9, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 64, 0, 32})
		m.expect(m.rd, "FramebufferUpdateRequest", []byte{3, 0, 0, 0, 0, 0, 0, 64, 0, 32})

		// 两个 zlib 矩形，一条消息拆成多条记录。
		msg := fbUpdate(2, zlibRect(0, 0, 4, 2, comp1), zlibRect(10, 5, 3, 3, comp2))
		for len(msg) > 0 {
			n := min(7, len(msg))
			m.send(msg[:n])
			msg = msg[n:]
		}
		// 跨消息：单独一条 FramebufferUpdate。
		m.send(fbUpdate(1, zlibRect(20, 10, 5, 2, comp3)))
		// Raw + 光标图像。
		m.send(fbUpdate(2, rawRect(30, 20, 2, 2, rawA), cat(rectHdr(0, 0, 0, 0, 1104), u32(1), u32(3), []byte{1, 2, 3})))
		// LastRect。
		m.send(fbUpdate(0xffff, rawRect(40, 20, 3, 1, rawB), rectHdr(0, 0, 0, 0, -224)))
		// 额外一条 Bell，确认上面都被正确消费。
		m.send([]byte{2})
	})
	if err != nil {
		t.Fatal(err)
	}
	info := sess.ServerInit()
	if info.Width != 100 || info.Height != 80 || info.Name != "测试 Mac" || info.Flags != 0x12 || !info.Accepts(0x1d) || info.Accepts(0x1e) {
		t.Fatalf("ServerInit 不符：%+v", info)
	}
	if b := sess.Framebuffer().Bounds(); b.Dx() != 100 || b.Dy() != 80 {
		t.Fatalf("初始帧缓冲 %v", b)
	}

	u := mustUpdate(t, sess) // MiscStatus 和 Bell 已在明文阶段处理，这里是布局
	wantLayout := Layout{PointsWidth: 32, PointsHeight: 16, PixelWidth: 64, PixelHeight: 32, CurrentDisplay: 7, Flags: 0x0c, Scale: 1}
	if u.Layout != nil {
		if len(u.Layout.Displays) == 0 {
			t.Fatal("布局应带显示器记录")
		}
		l := *u.Layout
		l.Displays = nil
		u.Layout = &l
	}
	if u.Layout == nil || !reflect.DeepEqual(*u.Layout, wantLayout) || !u.Resized {
		t.Fatalf("布局更新不符：%+v", u)
	}
	if b := sess.Framebuffer().Bounds(); b.Dx() != 64 || b.Dy() != 32 {
		t.Fatalf("帧缓冲 %v", b)
	}

	u = mustUpdate(t, sess)
	wantRects := []image.Rectangle{image.Rect(0, 0, 4, 2), image.Rect(10, 5, 13, 8)}
	if len(u.Rects) != 2 || u.Rects[0] != wantRects[0] || u.Rects[1] != wantRects[1] {
		t.Fatalf("zlib 矩形 %v", u.Rects)
	}
	checkPixels(t, sess.Framebuffer(), 0, 0, 4, 2, raw1)
	checkPixels(t, sess.Framebuffer(), 10, 5, 3, 3, raw2)

	// 最重要：第二次 ReadUpdate 读取同一条 zlib 流的下一段，此时输入缓冲区已被读空过。
	if sess.zin.pos != len(sess.zin.buf) {
		t.Fatalf("期望此时输入缓冲区已读空，剩余 %d 字节", len(sess.zin.buf)-sess.zin.pos)
	}
	u = mustUpdate(t, sess)
	if len(u.Rects) != 1 || u.Rects[0] != image.Rect(20, 10, 25, 12) {
		t.Fatalf("跨消息 zlib 矩形 %v", u.Rects)
	}
	checkPixels(t, sess.Framebuffer(), 20, 10, 5, 2, raw3)

	u = mustUpdate(t, sess)
	if len(u.Rects) != 1 {
		t.Fatalf("Raw 更新 %v", u.Rects)
	}
	checkPixels(t, sess.Framebuffer(), 30, 20, 2, 2, rawA)

	u = mustUpdate(t, sess)
	if len(u.Rects) != 1 || u.Rects[0] != image.Rect(40, 20, 43, 21) {
		t.Fatalf("LastRect 更新 %v", u.Rects)
	}
	checkPixels(t, sess.Framebuffer(), 40, 20, 3, 1, rawB)

	if u = mustUpdate(t, sess); !u.Bell {
		t.Fatalf("期望 Bell：%+v", u)
	}
}

func mustUpdate(t *testing.T, s *Session) Update {
	t.Helper()
	u, err := s.ReadUpdate()
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestCursorUpdate(t *testing.T) {
	sess, err := startPair(t, 320, 240, 0, nil, func(m *fakeMac) {
		m.readN(m.rd, 20+4+44)
		m.send(fbUpdate(4,
			rectHdr(100, 200, 0, 0, 1100),
			cat(rectHdr(4, 5, 28, 40, 1104), u32(1000), u32(3), []byte{1, 2, 3}),
			cat(rectHdr(0, 0, 0, 0, 1104), u32(1001), u32(0)),
			rectHdr(101, 202, 0, 0, 1100),
		))
	})
	if err != nil {
		t.Fatal(err)
	}
	update := mustUpdate(t, sess)
	if update.CursorPos == nil || *update.CursorPos != image.Pt(101, 202) {
		t.Fatalf("最后的光标位置：%v，期望 (101,202)", update.CursorPos)
	}
	want := []CursorImage{
		{CacheID: 1000, Store: true, HotX: 4, HotY: 5, Width: 28, Height: 40},
		{CacheID: 1001},
	}
	if len(update.Cursors) != len(want) {
		t.Fatalf("光标记录数：%d，期望 %d", len(update.Cursors), len(want))
	}
	for index, cursor := range update.Cursors {
		if cursor != want[index] {
			t.Fatalf("光标记录 %d：%+v，期望 %+v（无图像）", index, cursor, want[index])
		}
	}
}

func flushedCursor(t *testing.T, pixels []byte) []byte {
	t.Helper()
	var compressed bytes.Buffer
	writer := zlib.NewWriter(&compressed)
	if _, err := writer.Write(pixels); err != nil {
		t.Fatal(err)
	}
	if err := writer.Flush(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}

func TestCursorPixels(t *testing.T) {
	sample := flushedCursor(t, []byte{
		9, 27, 80, 5, 30, 60, 90, 0,
		200, 150, 100, 1, 51, 102, 153, 255,
		0, 255, 128, 85,
	})
	oversize := flushedCursor(t, make([]byte, 5*513))
	store := func(id uint32, width, height int, compressed []byte) []byte {
		return cat(rectHdr(1, 0, width, height, encCursorImage), u32(id), u32(uint32(len(compressed))), compressed)
	}
	sess, err := startPair(t, 320, 240, 0, nil, func(m *fakeMac) {
		m.readN(m.rd, 20+4+44)
		m.send(fbUpdate(7, store(1000, 2, 2, sample), store(1001, 2, 3, sample), store(1002, 513, 1, oversize),
			store(1003, 1, 513, oversize), store(1004, 0, 2, sample),
			cat(rectHdr(0, 0, 0, 0, encCursorImage), u32(1000), u32(0)), rectHdr(8, 9, 0, 0, encCursorPos)))
	})
	if err != nil {
		t.Fatal(err)
	}
	update := mustUpdate(t, sess)
	if len(update.Cursors) != 6 || update.CursorPos == nil || *update.CursorPos != image.Pt(8, 9) {
		t.Fatalf("光标记录不完整：%+v", update)
	}
	img := update.Cursors[0].Image
	want := []byte{0, 0, 0, 0, 90, 60, 30, 255, 50, 75, 100, 128, 51, 34, 17, 85}
	if img == nil || img.Bounds() != image.Rect(0, 0, 2, 2) || !bytes.Equal(img.Pix, want) {
		t.Fatalf("解码图像：%v，期望 2×2，像素 %v", img, want)
	}
	for _, cursor := range update.Cursors[1:5] {
		if !cursor.Store || cursor.Image != nil {
			t.Fatalf("长度不足或尺寸无效的 STORE：%+v", cursor)
		}
	}
	if got := update.Cursors[5]; got != (CursorImage{CacheID: 1000}) {
		t.Fatalf("SELECT：%+v", got)
	}
}

// 明文阶段的 MiscStatus 和 Bell 应被跳过；这里单独验证记录层内的 MiscStatus 和 Bell 事件。
func TestMiscStatusAndBell(t *testing.T) {
	sess, err := startPair(t, 10, 10, 0, nil, func(m *fakeMac) {
		m.readN(m.rd, 20+4+44)
		m.send(cat([]byte{0x14, 0}, u16(4), []byte{0, 0, 0x04, 0x4f}))
		m.send([]byte{2})
		m.send(cat([]byte{3, 0, 0, 0}, u32(2), []byte("hi")))
	})
	if err != nil {
		t.Fatal(err)
	}
	if u := mustUpdate(t, sess); len(u.MiscStatus) != 1 || u.MiscStatus[0] != 0x044f {
		t.Fatalf("MiscStatus：%+v", u)
	}
	if u := mustUpdate(t, sess); !u.Bell {
		t.Fatal("期望 Bell")
	}
	mustUpdate(t, sess)
}

func TestAccepts(t *testing.T) {
	var s ServerInit
	s.Commands[0] = 0x80
	s.Commands[3] = 0x04
	if !s.Accepts(0) || s.Accepts(1) || !s.Accepts(0x1d) || s.Accepts(0x1c) {
		t.Fatal("位序不符")
	}
}

func TestStartRejects(t *testing.T) {
	cases := []struct {
		name  string
		w     int
		flags uint32
		mid   []byte
	}{
		{"只能观察", 10, 0x01, nil},
		{"不允许截屏", 10, 0x08, nil},
		{"宽为 0", 0, 0, nil},
		{"宽为 16385", 16385, 0, nil},
		{"明文未知消息", 10, 0, []byte{0x7f}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := startPair(t, tc.w, 10, tc.flags, tc.mid, func(*fakeMac) {}); err == nil {
				t.Fatal("期望返回错误")
			}
		})
	}
}

func TestReadUpdateErrors(t *testing.T) {
	cases := []struct {
		name string
		msg  []byte
		want string
	}{
		{"未知消息类型", []byte{0x7f}, "7f"},
		{"未知编码", fbUpdate(1, rectHdr(0, 0, 0, 0, 0x1234)), "4660"},
		{"超出帧缓冲", fbUpdate(1, rawRect(8, 8, 4, 4, pixels(4, 4, 0))), "超出"},
		{"布局像素宽 20000", fbUpdate(1, layoutRect(10, 10, 20000, 10)), "20000"},
		{"第二次 rekey", fbUpdate(1, rectHdr(0, 0, 0, 0, 1103), make([]byte, 36)), "rekey"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess, err := startPair(t, 10, 10, 0, nil, func(m *fakeMac) {
				m.readN(m.rd, 20+4+44)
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

func TestZlibInputCompaction(t *testing.T) {
	z := &zlibInput{}
	_, _ = z.Write([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	got := make([]byte, 7)
	if _, err := io.ReadFull(z, got); err != nil {
		t.Fatal(err)
	}
	_, _ = z.Write([]byte{10, 11, 12, 13, 14})
	if z.pos != 0 || len(z.buf) > 8 {
		t.Fatalf("缓冲区未压缩：pos=%d len=%d", z.pos, len(z.buf))
	}
	rest := make([]byte, 8)
	if _, err := io.ReadFull(z, rest); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rest, []byte{7, 8, 9, 10, 11, 12, 13, 14}) {
		t.Fatalf("读出 %v", rest)
	}
	if _, err := z.Read(make([]byte, 1)); err != errZlibStarved {
		t.Fatalf("Read 错误 %v，期望 errZlibStarved", err)
	}
	if _, err := z.ReadByte(); err != errZlibStarved {
		t.Fatalf("ReadByte 错误 %v，期望 errZlibStarved", err)
	}
}
