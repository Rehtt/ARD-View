package rfb

import (
	"encoding/binary"
	"fmt"
	"io"
)

const ProtocolVersion = "RFB 003.889\n"

const (
	SecurityVNC          byte = 2
	SecurityAppleDH      byte = 30
	SecurityAskToObserve byte = 31
	SecurityAskToControl byte = 32
	SecurityAppleRSA     byte = 33
	SecurityExpected     byte = 34
	SecurityKerberos     byte = 35
	SecuritySRP          byte = 36
)

func SecurityTypeName(securityType byte) string {
	switch securityType {
	case SecurityVNC:
		return "VNC 密码"
	case SecurityAppleDH:
		return "Apple Diffie-Hellman"
	case SecurityAskToObserve:
		return "请求 Mac 用户允许观察"
	case SecurityAskToControl:
		return "请求 Mac 用户允许控制"
	case SecurityAppleRSA:
		return "Apple RSA（RSA1）"
	case SecurityExpected:
		return "预期连接（共享密钥）"
	case SecurityKerberos:
		return "Kerberos"
	case SecuritySRP:
		return "SRP"
	default:
		return "未知"
	}
}

type RefusedError struct {
	Reason string
}

func (err *RefusedError) Error() string {
	return "服务端拒绝连接：" + err.Reason
}

// Handshake 交换版本并读取认证类型，不选择类型；调用方负责超时和关闭连接。
func Handshake(rw io.ReadWriter) ([]byte, error) {
	var version [len(ProtocolVersion)]byte
	if _, err := io.ReadFull(rw, version[:]); err != nil {
		return nil, fmt.Errorf("读取服务端版本：%w", err)
	}
	if string(version[:]) != ProtocolVersion {
		return nil, fmt.Errorf("不是 Mac 屏幕共享服务：收到版本 %q", version[:])
	}
	written, err := rw.Write(version[:])
	if err != nil {
		return nil, fmt.Errorf("发送客户端版本：%w", err)
	}
	if written != len(version) {
		return nil, fmt.Errorf("发送客户端版本：%w", io.ErrShortWrite)
	}

	var count [1]byte
	if _, err := io.ReadFull(rw, count[:]); err != nil {
		return nil, fmt.Errorf("读取认证类型数量：%w", err)
	}
	if count[0] == 0 {
		return nil, readRefusal(rw)
	}
	types := make([]byte, count[0])
	if _, err := io.ReadFull(rw, types); err != nil {
		return nil, fmt.Errorf("读取认证类型列表：%w", err)
	}
	return types, nil
}

func readRefusal(reader io.Reader) error {
	var length [4]byte
	if _, err := io.ReadFull(reader, length[:]); err != nil {
		return fmt.Errorf("读取拒绝原因长度：%w", err)
	}
	size := binary.BigEndian.Uint32(length[:])
	// 长度来自网络，限制错误文本大小，避免按不可信长度分配数 GiB 内存。
	const maxReasonSize = 1 << 20
	if size > maxReasonSize {
		return fmt.Errorf("服务端拒绝连接：原因长度 %d 字节超过限制 %d", size, maxReasonSize)
	}
	reason := make([]byte, size)
	if _, err := io.ReadFull(reader, reason); err != nil {
		return fmt.Errorf("读取拒绝原因：%w", err)
	}
	return &RefusedError{Reason: string(reason)}
}
