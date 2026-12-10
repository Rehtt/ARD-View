//go:build !linux && !windows

package tcpinfo

import (
	"net"
	"time"
)

// RTT 在不支持读取内核往返时间的平台上返回 0, false。
func RTT(net.Conn) (time.Duration, bool) { return 0, false }
