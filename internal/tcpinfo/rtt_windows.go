//go:build windows

package tcpinfo

import (
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows SDK 的 mstcpip.h 将 SIO_TCP_INFO 定义为 _WSAIORW(IOC_VENDOR, 39)。
const sioTCPInfo = 0xD8000027

// 字段顺序与宽度取自微软文档 TCP_INFO_v0（mstcpip.h）：
// https://learn.microsoft.com/en-us/windows/win32/api/mstcpip/ns-mstcpip-tcp_info_v0
type tcpInfoV0 struct {
	State             int32
	Mss               uint32
	ConnectionTimeMs  uint64
	TimestampsEnabled uint8
	RttUs             uint32
	MinRttUs          uint32
	BytesInFlight     uint32
	Cwnd              uint32
	SndWnd            uint32
	RcvWnd            uint32
	RcvBuf            uint32
	BytesOut          uint64
	BytesIn           uint64
	BytesReordered    uint32
	BytesRetrans      uint32
	FastRetrans       uint32
	DupAcksIn         uint32
	TimeoutEpisodes   uint32
	SynRetrans        uint8
}

func socketRTT(fd uintptr) (time.Duration, bool) {
	var version uint32
	var info tcpInfoV0
	var returned uint32
	err := windows.WSAIoctl(windows.Handle(fd), sioTCPInfo,
		(*byte)(unsafe.Pointer(&version)), uint32(unsafe.Sizeof(version)),
		(*byte)(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), &returned, nil, 0)
	if err != nil || returned < uint32(unsafe.Sizeof(info)) {
		return 0, false
	}
	return time.Duration(info.RttUs) * time.Microsecond, true
}
