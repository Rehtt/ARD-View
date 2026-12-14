package remote

import (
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
