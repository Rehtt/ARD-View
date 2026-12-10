package remote

import (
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
	c := &Conn{rd: rd}
	if n, ok := c.BytesRead(); !ok || n != 305 {
		t.Fatalf("BytesRead = %d, %v", n, ok)
	}
}
