//go:build linux || windows

// Package tcpinfo 读取 TCP 连接的内核统计信息。
package tcpinfo

import (
	"net"
	"syscall"
	"time"
)

// RTT 返回内核为 conn 测得的平滑往返时间。conn 不是 TCP 连接、平台不支持或查询失败时 ok 为假。
func RTT(conn net.Conn) (rtt time.Duration, ok bool) {
	socket, ok := conn.(syscall.Conn)
	if !ok {
		return 0, false
	}
	raw, err := socket.SyscallConn()
	if err != nil {
		return 0, false
	}
	err = raw.Control(func(fd uintptr) {
		rtt, ok = socketRTT(fd)
	})
	if err != nil {
		return 0, false
	}
	return rtt, ok
}
