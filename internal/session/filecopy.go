package session

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"unicode/utf8"
)

// maxFileCopyBody 是 0x22 消息正文（[ver kind sid arg] + payload）的长度上限。
const maxFileCopyBody = 1 << 20

// 0x22 消息的 kind。
const (
	FileCopyKindStartFileSend    uint16 = 1
	FileCopyKindStartFileReceive uint16 = 2
	FileCopyKindStat             uint16 = 100
	FileCopyKindAttributes       uint16 = 101
	FileCopyKindData             uint16 = 102
	FileCopyKindEnd              uint16 = 104
	FileCopyKindStatus           uint16 = 200
)

// 文件传输协议常量。
const (
	FileCopyChunkSize           = 65536
	FileCopySID          uint32 = 2
	fileCopyMaxPath             = math.MaxUint16
	fileCopyAttrMode            = uint16(0o100644)
	fileCopyItemTypeFile        = 0x01
)

// FileCopyMessage 是一条 0x22 文件传输消息。线上帧格式为：
//
//	[0x22][sub][be32 L][be16 ver][be16 kind][be32 sid][be32 arg][payload]
//
// 其中 L = 12 + len(payload)。
type FileCopyMessage struct {
	Sub     byte
	Ver     uint16
	Kind    uint16
	SID     uint32
	Arg     uint32
	Payload []byte
}

// ValidFileCopyPath 报告路径是否可作为 0x22 的路径字段：非空、合法 UTF-8、无 NUL，且字节长度不超过 65535。
func ValidFileCopyPath(path string) bool {
	if path == "" || !utf8.ValidString(path) || len(path) > fileCopyMaxPath {
		return false
	}
	return !strings.ContainsRune(path, 0)
}

// ValidFileCopyName 报告文件名是否可作为 0x22 的文件名：非空、不是 "."/".."，合法 UTF-8，
// 不含 "/" 或 NUL，且字节长度不超过 65535。
func ValidFileCopyName(name string) bool {
	if name == "" || name == "." || name == ".." || !utf8.ValidString(name) || len(name) > fileCopyMaxPath {
		return false
	}
	return !strings.ContainsRune(name, '/') && !strings.ContainsRune(name, 0)
}

func checkFileCopySize(size int64) error {
	if size < 0 || size > math.MaxUint32 {
		return fmt.Errorf("文件大小 %d 超出 uint32 范围", size)
	}
	return nil
}

// FileCopyPathPayload 构造 0x22 路径字段：be32(4) + be16(len) + path，末尾是否加 NUL 由调用方决定。
func fileCopyPathPayload(path string) []byte {
	payload := binary.BigEndian.AppendUint32(nil, 4)
	payload = binary.BigEndian.AppendUint16(payload, uint16(len(path)))
	return append(payload, path...)
}

// NewFileCopyStartFileSend 构造下载请求 StartFileSend；路径 payload 末尾不加 NUL。
func NewFileCopyStartFileSend(path string) (FileCopyMessage, error) {
	if !ValidFileCopyPath(path) {
		return FileCopyMessage{}, errors.New("文件传输路径无效")
	}
	return FileCopyMessage{
		Sub: 2, Ver: 1, Kind: FileCopyKindStartFileSend, SID: FileCopySID, Arg: 1,
		Payload: fileCopyPathPayload(path),
	}, nil
}

// NewFileCopyStartFileReceive 构造上传请求 StartFileReceive；目录 payload 末尾带 NUL，长度字段不含 NUL。
func NewFileCopyStartFileReceive(dir string) (FileCopyMessage, error) {
	if !ValidFileCopyPath(dir) {
		return FileCopyMessage{}, errors.New("文件传输目录无效")
	}
	return FileCopyMessage{
		Sub: 2, Ver: 1, Kind: FileCopyKindStartFileReceive, SID: FileCopySID, Arg: 1,
		Payload: append(fileCopyPathPayload(dir), 0),
	}, nil
}

// NewFileCopyStat 构造普通文件 Stat 消息（48 字节 payload）。
func NewFileCopyStat(size int64) (FileCopyMessage, error) {
	if err := checkFileCopySize(size); err != nil {
		return FileCopyMessage{}, err
	}
	payload := make([]byte, 48)
	binary.BigEndian.PutUint32(payload[8:], uint32(size))
	binary.BigEndian.PutUint32(payload[16:], uint32(size))
	binary.BigEndian.PutUint32(payload[24:], 1)
	return FileCopyMessage{
		Sub: 0, Ver: 1, Kind: FileCopyKindStat, SID: FileCopySID, Arg: 1, Payload: payload,
	}, nil
}

// NewFileCopyAttributes 构造普通文件 Attributes 消息（100+len(name) 字节 payload）。
func NewFileCopyAttributes(name string, size int64) (FileCopyMessage, error) {
	if !ValidFileCopyName(name) {
		return FileCopyMessage{}, errors.New("文件传输文件名无效")
	}
	if err := checkFileCopySize(size); err != nil {
		return FileCopyMessage{}, err
	}
	payload := make([]byte, 100+len(name))
	binary.BigEndian.PutUint32(payload[42:], uint32(size))
	binary.BigEndian.PutUint16(payload[0x5a:], fileCopyAttrMode)
	binary.BigEndian.PutUint16(payload[0x60:], uint16(len(name)))
	copy(payload[0x64:], name)
	return FileCopyMessage{
		Sub: 0, Ver: 1, Kind: FileCopyKindAttributes, SID: FileCopySID,
		Arg: uint32(fileCopyItemTypeFile) << 24, Payload: payload,
	}, nil
}

// NewFileCopyData 构造文件数据块消息；块大小不能超过 FileCopyChunkSize。
func NewFileCopyData(chunk []byte) (FileCopyMessage, error) {
	if len(chunk) > FileCopyChunkSize {
		return FileCopyMessage{}, fmt.Errorf("文件数据块 %d 字节超过上限 %d", len(chunk), FileCopyChunkSize)
	}
	return FileCopyMessage{
		Sub: 0, Ver: 1, Kind: FileCopyKindData, SID: FileCopySID,
		Arg: uint32(len(chunk)), Payload: append([]byte(nil), chunk...),
	}, nil
}

// NewFileCopyEnd 构造文件传输结束消息。
func NewFileCopyEnd() FileCopyMessage {
	return FileCopyMessage{Sub: 0, Ver: 1, Kind: FileCopyKindEnd, SID: FileCopySID, Arg: 0}
}

// FileCopyStatus 是 kind=200 状态消息的解码结果。
type FileCopyStatus struct {
	ErrorCode  uint16 // arg 高 16 位
	NameLength uint16 // arg 低 16 位，不含末尾 NUL
	Name       string // payload 中文件名，去掉末尾 NUL
	Valid      bool   // 长度、边界与末尾 NUL 均符合约定
	Warning    string // 格式无效时的原因
}

// ParseFileCopyStatus 解码 kind=200 状态消息并校验 payload 格式。
func ParseFileCopyStatus(m FileCopyMessage) FileCopyStatus {
	s := FileCopyStatus{
		ErrorCode:  uint16(m.Arg >> 16),
		NameLength: uint16(m.Arg & 0xffff),
	}
	payload := m.Payload
	n := int(s.NameLength)
	if n > len(payload) {
		s.Warning = fmt.Sprintf("文件名长度 %d 超过 payload 长度 %d", n, len(payload))
		return s
	}
	s.Name = string(payload[:n])
	if n >= len(payload) {
		s.Warning = fmt.Sprintf("payload 长度 %d 缺少末尾 NUL", len(payload))
		return s
	}
	if payload[n] != 0 {
		s.Warning = fmt.Sprintf("payload 第 %d 字节不是 NUL（0x%02x）", n, payload[n])
		return s
	}
	if len(payload) != n+1 {
		s.Warning = fmt.Sprintf("payload 在末尾 NUL 后还有 %d 字节", len(payload)-n-1)
		return s
	}
	s.Valid = true
	return s
}

// SavedName 返回服务端实际保存的文件名：仅当没有错误、格式有效且文件名安全时为真。
func (s FileCopyStatus) SavedName() (string, bool) {
	if s.ErrorCode != 0 || !s.Valid || !ValidFileCopyName(s.Name) {
		return "", false
	}
	return s.Name, true
}

// ParseFileCopyStat 解析 kind=100 Stat 消息里的文件大小（offset 8 的 be32）。
func ParseFileCopyStat(m FileCopyMessage) (uint32, error) {
	if len(m.Payload) < 12 {
		return 0, fmt.Errorf("stat 消息 payload 只有 %d 字节，至少需要 12 字节", len(m.Payload))
	}
	return binary.BigEndian.Uint32(m.Payload[8:]), nil
}

// Marshal 按 0x22 帧格式编码消息；payload 超过 uint32 可表示范围时返回 nil。
func (m FileCopyMessage) Marshal() []byte {
	if uint64(len(m.Payload)) > math.MaxUint32-12 {
		return nil
	}
	msg := make([]byte, 6+12+len(m.Payload))
	msg[0] = 0x22
	msg[1] = m.Sub
	binary.BigEndian.PutUint32(msg[2:], uint32(12+len(m.Payload)))
	binary.BigEndian.PutUint16(msg[6:], m.Ver)
	binary.BigEndian.PutUint16(msg[8:], m.Kind)
	binary.BigEndian.PutUint32(msg[10:], m.SID)
	binary.BigEndian.PutUint32(msg[14:], m.Arg)
	copy(msg[18:], m.Payload)
	return msg
}

// SendFileCopy 发送一条 0x22 文件传输消息。可从其他 goroutine 调用。
func (s *Session) SendFileCopy(m FileCopyMessage) error {
	if !s.info.Accepts(0x22) {
		return errors.New("服务端不接受文件传输消息 0x22")
	}
	msg := m.Marshal()
	if msg == nil {
		return errors.New("0x22 消息 payload 过长")
	}
	return s.send(msg)
}

// readFileCopy 读取一条 0x22 消息正文（类型字节已读）。
func (s *Session) readFileCopy(u *Update) error {
	var head [5]byte
	if _, err := io.ReadFull(s.br, head[:]); err != nil {
		return fmt.Errorf("读取 0x22 消息头：%w", noEOF(err))
	}
	length := binary.BigEndian.Uint32(head[1:])
	if length < 12 {
		return fmt.Errorf("0x22 消息长度 %d 小于 12", length)
	}
	if length > maxFileCopyBody {
		return fmt.Errorf("0x22 消息长度 %d 超过上限 %d", length, maxFileCopyBody)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(s.br, body); err != nil {
		return fmt.Errorf("读取 0x22 正文：%w", noEOF(err))
	}
	u.FileCopy = append(u.FileCopy, FileCopyMessage{
		Sub:     head[0],
		Ver:     binary.BigEndian.Uint16(body[0:2]),
		Kind:    binary.BigEndian.Uint16(body[2:4]),
		SID:     binary.BigEndian.Uint32(body[4:8]),
		Arg:     binary.BigEndian.Uint32(body[8:12]),
		Payload: body[12:],
	})
	return nil
}
