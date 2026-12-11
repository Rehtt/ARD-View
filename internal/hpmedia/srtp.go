package hpmedia

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/binary"
	"errors"

	"github.com/pion/srtp/v3"
)

// 可比较的哨兵错误。
var (
	ErrNotRTP = errors.New("hpmedia: 不是可用的 RTP 包")
	ErrRTCP   = errors.New("hpmedia: 这是 RTCP 包")
	// ErrForged 表示认证失败。pion 的其他错误（包太短、解密失败等）区分不了，也统一归为此项。
	ErrForged = errors.New("hpmedia: 认证失败")
	// ErrStale 表示重复，或序号不新于该 SSRC 已收到的最大序号。
	ErrStale = errors.New("hpmedia: 重复或过旧的包")
)

const (
	srtpTagLen  = 10 // HMAC-SHA1-80
	replayWin   = 64
	extProfile  = 0x9301
	extVaries   = 0x0030
	extRefresh  = 0x0020
	masterKeyLn = 32
)

// RTPHeader 是 RTP 头部字段。
type RTPHeader struct {
	PayloadType uint8
	Marker      bool
	Sequence    uint16
	Timestamp   uint32
	SSRC        uint32
	// Refresh 是 Mac 对 Refresh 请求的应答标记（头扩展 profile 去掉 0x0030 位后为 0x9301 且带 0x0020 位）。
	Refresh bool
}

// IsRTCP 判断数据报是否为 RTCP（第二字节 200..207）。
func IsRTCP(data []byte) bool {
	return len(data) >= 2 && data[1] >= 200 && data[1] <= 207
}

func newContext(master [46]byte) (*srtp.Context, error) {
	// 错误里不带主密钥。
	return srtp.CreateContext(master[:masterKeyLn], master[masterKeyLn:],
		srtp.ProtectionProfileAes256CmHmacSha1_80,
		srtp.SRTPReplayProtection(replayWin), srtp.SRTCPReplayProtection(replayWin))
}

// Receiver 认证并解密 Mac 发来的 SRTP 包，以及认证 Mac 的 SRTCP 报告。
// 一个视频腿或音频腿一个。不是并发安全的。
type Receiver struct {
	ctx *srtp.Context
	// pion 的重放窗口会接受窗口内乱序到达的旧包，这里按 SSRC 记录已认证的最大索引，
	// 序号不新于它的包一律拒绝。
	rtpLast  map[uint32]rtpPos
	rtcpLast map[uint32]uint32
}

type rtpPos struct {
	seq uint16
	roc uint32
}

// NewReceiver 用 Mac→查看端的 46 字节主密钥（32 字节密钥 + 14 字节盐）创建 Receiver。
func NewReceiver(master [46]byte) (*Receiver, error) {
	ctx, err := newContext(master)
	if err != nil {
		return nil, errors.New("hpmedia: 创建 SRTP 上下文失败")
	}
	return &Receiver{ctx: ctx, rtpLast: map[uint32]rtpPos{}, rtcpLast: map[uint32]uint32{}}, nil
}

func parseRTP(data []byte) (RTPHeader, error) {
	if len(data) < 12 || data[0]>>6 != 2 {
		return RTPHeader{}, ErrNotRTP
	}
	if IsRTCP(data) {
		return RTPHeader{}, ErrRTCP
	}
	at := 12 + 4*int(data[0]&0x0f)
	refresh := false
	if data[0]&0x10 != 0 {
		if len(data) < at+4 {
			return RTPHeader{}, ErrNotRTP
		}
		profile := binary.BigEndian.Uint16(data[at:])
		refresh = profile&^extVaries == extProfile && profile&extRefresh != 0
		at += 4 + 4*int(binary.BigEndian.Uint16(data[at+2:]))
	}
	if len(data) < at+srtpTagLen {
		return RTPHeader{}, ErrNotRTP
	}
	return RTPHeader{
		PayloadType: data[1] & 0x7f,
		Marker:      data[1]&0x80 != 0,
		Sequence:    binary.BigEndian.Uint16(data[2:]),
		Timestamp:   binary.BigEndian.Uint32(data[4:]),
		SSRC:        binary.BigEndian.Uint32(data[8:]),
		Refresh:     refresh,
	}, nil
}

// guessROC 按 RFC 3711 附录 A 猜序号对应的翻转计数。
func (p rtpPos) guessROC(seq uint16) uint32 {
	if p.seq < 0x8000 {
		if seq-p.seq > 0x8000 && seq > p.seq {
			return p.roc - 1
		}
		return p.roc
	}
	if seq < p.seq-0x8000 {
		return p.roc + 1
	}
	return p.roc
}

// RTP 认证并解密一个数据报，返回头部和明文负载。负载是新分配的切片，不引用 data。
// RTCP 返回 ErrRTCP（调用方转 RTCP 方法）；认证失败返回 ErrForged；
// 重复或不新于该 SSRC 已收到的最大序号返回 ErrStale。
func (r *Receiver) RTP(data []byte) (RTPHeader, []byte, error) {
	h, err := parseRTP(data)
	if err != nil {
		return RTPHeader{}, nil, err
	}
	last, known := r.rtpLast[h.SSRC]
	roc := uint32(0)
	if known {
		roc = last.guessROC(h.Sequence)
		if idx := uint64(roc)<<16 | uint64(h.Sequence); idx <= uint64(last.roc)<<16|uint64(last.seq) {
			// 只做拒绝，不改状态；伪造的包不会借此改动记录。
			return RTPHeader{}, nil, ErrStale
		}
	}
	// pion 会改动输入以外的状态，不改 data；它自己的重放错误（不可导出）也归入 ErrForged。
	plain, err := r.ctx.DecryptRTP(nil, data, nil)
	if err != nil {
		return RTPHeader{}, nil, ErrForged
	}
	r.rtpLast[h.SSRC] = rtpPos{seq: h.Sequence, roc: roc}
	// pion 返回头部加明文负载，去掉头部。
	hdrLen := len(plain) - (len(data) - srtpTagLen - headerLen(data))
	return h, plain[hdrLen:], nil
}

// headerLen 返回 RTP 头（含 CSRC 与扩展）的长度，data 已通过 parseRTP。
func headerLen(data []byte) int {
	at := 12 + 4*int(data[0]&0x0f)
	if data[0]&0x10 != 0 {
		at += 4 + 4*int(binary.BigEndian.Uint16(data[at+2:]))
	}
	return at
}

// RTCP 认证一个 SRTCP 数据报，返回第一个 RTCP 包的类型（200 发送者报告、201 接收者报告…）。
// 认证失败返回 ErrForged；重复或不新于该 SSRC 已收到的最大索引返回 ErrStale。
func (r *Receiver) RTCP(data []byte) (uint8, error) {
	if len(data) < 8+4+srtpTagLen || data[0]>>6 != 2 {
		return 0, ErrNotRTP
	}
	ssrc := binary.BigEndian.Uint32(data[4:])
	end := len(data) - srtpTagLen
	index := binary.BigEndian.Uint32(data[end-4:]) & 0x7fffffff
	if last, ok := r.rtcpLast[ssrc]; ok && index <= last {
		return 0, ErrStale
	}
	plain, err := r.ctx.DecryptRTCP(nil, data, nil)
	if err != nil || len(plain) < 2 {
		return 0, ErrForged
	}
	r.rtcpLast[ssrc] = index
	return plain[1], nil
}

// Sender 用查看端→Mac 的密钥保护本端发出的 RTCP。
//
// pion 的 EncryptRTCP 先自增再使用索引，第一个包的索引是 1，而 Mac 侧约定从 0 开始
// （与 zDesk 的独立实现向量一致），所以这里按 RFC 3711 §4.3 派生 SRTCP 会话密钥，
// 加密和认证用标准库的 AES-CTR 与 HMAC-SHA1，没有自写密码原语。
type Sender struct {
	block cipher.Block
	auth  []byte
	salt  [16]byte // 14 字节盐左对齐，末尾补两个零字节
	index uint32
}

// NewSender 用查看端→Mac 的 46 字节主密钥创建 Sender。
func NewSender(master [46]byte) (*Sender, error) {
	mb, err := aes.NewCipher(master[:masterKeyLn])
	if err != nil {
		return nil, errors.New("hpmedia: 创建 SRTCP 密钥失败")
	}
	// label 3 加密密钥，4 认证密钥，5 盐（key_derivation_rate = 0）。
	derive := func(label byte, n int) []byte {
		var iv [16]byte
		copy(iv[:], master[masterKeyLn:])
		iv[7] ^= label
		out := make([]byte, n)
		cipher.NewCTR(mb, iv[:]).XORKeyStream(out, out)
		return out
	}
	block, err := aes.NewCipher(derive(3, 32))
	if err != nil {
		return nil, errors.New("hpmedia: 创建 SRTCP 密钥失败")
	}
	s := &Sender{block: block, auth: derive(4, 20)}
	copy(s.salt[:], derive(5, 14))
	return s, nil
}

// RTCP 保护一个 RTCP 包（E=1）：前 8 字节明文，其余加密，再接 E||index 和 10 字节标签。
// 索引从 0 递增。
func (s *Sender) RTCP(packet []byte) ([]byte, error) {
	if len(packet) < 8 {
		return nil, errors.New("hpmedia: RTCP 包太短")
	}
	iv := s.salt
	for i := 0; i < 4; i++ {
		iv[4+i] ^= packet[4+i]
		iv[10+i] ^= byte(s.index >> (24 - 8*uint(i)))
	}
	out := make([]byte, len(packet), len(packet)+4+srtpTagLen)
	copy(out, packet)
	cipher.NewCTR(s.block, iv[:]).XORKeyStream(out[8:], out[8:])
	out = binary.BigEndian.AppendUint32(out, 0x80000000|s.index)
	mac := hmac.New(sha1.New, s.auth)
	mac.Write(out)
	out = mac.Sum(out)[:len(out)+srtpTagLen]
	s.index = (s.index + 1) & 0x7fffffff
	return out, nil
}

// ReceiverReport 是不带报告块的接收者报告（8 字节）。
func ReceiverReport(ssrc uint32) []byte {
	p := []byte{0x80, 201, 0, 1, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(p[4:], ssrc)
	return p
}

// PLI 是 RFC 4585 的图像丢失指示（12 字节）。
func PLI(ssrc, mediaSSRC uint32) []byte {
	p := []byte{0x81, 206, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(p[4:], ssrc)
	binary.BigEndian.PutUint32(p[8:], mediaSSRC)
	return p
}

// ReferenceAck 是对图像 picture 的参考确认：APP 包，名字为数字 5（16 字节）。
func ReferenceAck(ssrc, picture uint32) []byte {
	p := []byte{0x80, 204, 0, 3, 0, 0, 0, 0, 0, 0, 0, 5, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(p[4:], ssrc)
	binary.BigEndian.PutUint32(p[12:], picture)
	return p
}

// Refresh 请求以最近确认的图像为参考的刷新图像，带流尺寸 w×h（16 字节）。
func Refresh(ssrc, mediaSSRC uint32, w, h uint16) []byte {
	p := []byte{0x82, 206, 0, 3, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(p[4:], ssrc)
	binary.BigEndian.PutUint32(p[8:], mediaSSRC)
	binary.BigEndian.PutUint16(p[12:], w)
	binary.BigEndian.PutUint16(p[14:], h)
	return p
}
