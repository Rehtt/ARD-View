package tcpinfo

import (
	"net"
	"runtime"
	"testing"
)

func TestRTTLoopback(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("仅在 Linux 上验证回环 TCP 的内核 RTT")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	client, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	peer, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer.Close() }()
	if rtt, ok := RTT(client); !ok || rtt < 0 {
		t.Fatalf("回环连接 RTT = (%v, %t)，期望非负且可用", rtt, ok)
	}
}

func TestRTTNonTCP(t *testing.T) {
	client, peer := net.Pipe()
	defer func() { _ = client.Close() }()
	defer func() { _ = peer.Close() }()
	if rtt, ok := RTT(client); ok {
		t.Fatalf("非 TCP 连接不应返回 RTT，得到 %v", rtt)
	}
}
