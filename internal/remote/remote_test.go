package remote

import (
	"encoding/binary"
	"errors"
	"github.com/Rehtt/ard-view/internal/session"
	"image"
	"io"
	"net"
	"testing"
)

func TestCountReader(t *testing.T) {
	a, b := net.Pipe()
	defer func() { _ = a.Close() }()
	rd := &countReader{Conn: b}
	go func() {
		_, _ = a.Write([]byte("hello"))
		_, _ = a.Write(make([]byte, 300))
		_ = a.Close()
	}()
	got, err := io.ReadAll(rd)
	if err != nil {
		t.Fatal(err)
	}
	if rd.n.Load() != uint64(len(got)) || len(got) != 305 {
		t.Fatalf("计数 %d，实际读到 %d", rd.n.Load(), len(got))
	}
}

func TestBytesReadStandardConn(t *testing.T) {
	rd := &countReader{}
	c := &Conn{rd: rd}
	if n, ok := c.BytesRead(); !ok || n != 0 {
		t.Fatalf("初始 BytesRead = %d, %v；期望 0, true", n, ok)
	}
	rd.n.Add(128)
	if n, ok := c.BytesRead(); !ok || n != 128 {
		t.Fatalf("累计 BytesRead = %d, %v；期望 128, true", n, ok)
	}
}

func TestClearFramebuffer(t *testing.T) {
	u := session.Update{Rects: []image.Rectangle{image.Rect(0, 0, 4, 4)}, Resized: true, MiscStatus: []uint16{2}}
	got := clearFramebuffer(u)
	if got.Rects != nil || got.Resized || len(got.MiscStatus) != 1 {
		t.Fatalf("应只清掉 Rects 和 Resized：%+v", got)
	}
}

func TestStandardConnHasNoVideo(t *testing.T) {
	c := &Conn{}
	if c.Video() != nil {
		t.Fatal("标准会话 Video 应为 nil")
	}
	c.RequestKeyframe() // 不应 panic
}

func TestHPRemoteIP(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() {
		if c, err := l.Accept(); err == nil {
			_ = c.Close()
		}
	}()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if ip, err := hpRemoteIP(c); err != nil || ip.String() != "127.0.0.1" {
		t.Fatalf("%v %v", ip, err)
	}
	// net.Pipe 的地址不是 TCP。
	a, b := net.Pipe()
	defer func() { _ = a.Close(); _ = b.Close() }()
	if _, err := hpRemoteIP(a); err == nil {
		t.Fatal("非 TCP 应报错")
	}
}

// recordDisplay 解析 virtualDisplay 发出的动态 0x1d，只留首个模式的像素和点尺寸。
type recordDisplay struct {
	sent [][2]int
	err  error
}

func (r *recordDisplay) send(msg []byte) error {
	if r.err != nil {
		return r.err
	}
	if msg[0] != 0x1d || binary.BigEndian.Uint32(msg[0x0c+0x7a:]) != 1 {
		panic("不是 dynamic 0x1d")
	}
	m := msg[0x0c+0x9c:]
	pw, ph := binary.BigEndian.Uint32(m[0:]), binary.BigEndian.Uint32(m[4:])
	if pw != binary.BigEndian.Uint32(m[8:]) || ph != binary.BigEndian.Uint32(m[12:]) {
		panic("像素与点尺寸不同")
	}
	r.sent = append(r.sent, [2]int{int(pw), int(ph)})
	return nil
}

func newTestVirtual(r *recordDisplay) *virtualDisplay {
	return &virtualDisplay{send: r.send, fallbackW: 1920, fallbackH: 1080}
}

func TestVirtualDisplayFirstLayoutUsesFallback(t *testing.T) {
	r := &recordDisplay{}
	v := newTestVirtual(r)
	if err := v.onLayout(); err != nil {
		t.Fatal(err)
	}
	if len(r.sent) != 1 || r.sent[0] != [2]int{1920, 1080} {
		t.Fatalf("发出 %v，期望一次 1920×1080", r.sent)
	}
	// 之后的布局不再触发发送。
	if err := v.onLayout(); err != nil || len(r.sent) != 1 {
		t.Fatalf("第二个布局不应发送：%v %v", r.sent, err)
	}
}

func TestVirtualDisplayRecordsBeforeLayout(t *testing.T) {
	r := &recordDisplay{}
	v := newTestVirtual(r)
	if err := v.resize(1280, 720); err != nil {
		t.Fatal(err)
	}
	if err := v.resize(1600, 900); err != nil {
		t.Fatal(err)
	}
	if len(r.sent) != 0 {
		t.Fatalf("布局前不应发送：%v", r.sent)
	}
	if err := v.onLayout(); err != nil {
		t.Fatal(err)
	}
	if len(r.sent) != 1 || r.sent[0] != [2]int{1600, 900} {
		t.Fatalf("发出 %v，期望一次最近记录的 1600×900", r.sent)
	}
}

func TestVirtualDisplayDedup(t *testing.T) {
	r := &recordDisplay{}
	v := newTestVirtual(r)
	_ = v.resize(1920, 1080)
	_ = v.onLayout() // 与当前尺寸相同也要发
	_ = v.resize(1920, 1080)
	_ = v.resize(1280, 720)
	_ = v.resize(1280, 720)
	_ = v.resize(1920, 1080)
	_ = v.resize(0, 720) // 无效尺寸忽略
	want := [][2]int{{1920, 1080}, {1280, 720}, {1920, 1080}}
	if len(r.sent) != len(want) {
		t.Fatalf("发出 %v，期望 %v", r.sent, want)
	}
	for i := range want {
		if r.sent[i] != want[i] {
			t.Fatalf("发出 %v，期望 %v", r.sent, want)
		}
	}
}

func TestVirtualDisplaySendError(t *testing.T) {
	r := &recordDisplay{err: errors.New("断开")}
	v := newTestVirtual(r)
	if err := v.onLayout(); err == nil {
		t.Fatal("发送失败应返回错误")
	}
	// 失败的尺寸不算已发出，之后的请求仍会重试。
	r.err = nil
	if err := v.resize(1920, 1080); err != nil || len(r.sent) != 1 {
		t.Fatalf("重试结果 %v %v", r.sent, err)
	}
}

func TestResizeDisplayStandardConn(t *testing.T) {
	if err := (&Conn{}).ResizeDisplay(1920, 1080); err != nil {
		t.Fatal(err)
	}
	r := &recordDisplay{}
	c := &Conn{virtual: newTestVirtual(r)}
	_ = c.virtual.onLayout()
	if err := c.ResizeDisplay(1280, 720); err != nil || len(r.sent) != 2 {
		t.Fatalf("虚拟显示器会话 ResizeDisplay：%v %v", r.sent, err)
	}
}
