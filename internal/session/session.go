// Package session 完成认证之后的会话建立，并处理记录层内的服务端消息。
package session

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"sync"
	"sync/atomic"

	"github.com/Rehtt/ard-view/internal/auth/rsa1"
	"github.com/Rehtt/ard-view/internal/hpmedia"
	"github.com/Rehtt/ard-view/internal/mvs"
	"github.com/Rehtt/ard-view/internal/record"
	"github.com/Rehtt/ard-view/internal/rfb"
)

// 来自网络的各种长度上限。
const (
	maxDimension    = 16384
	maxNameField    = 64 << 10
	maxCutText      = 1 << 20
	maxMiscStatus   = 64 << 10
	maxZlibBody     = 64 << 20
	maxAdaptiveBody = 64 << 20
	maxCursorBody   = 4 << 20
	maxDisplayInfo  = 32
	maxDisplays     = 25
	displayRecord   = 0x38
	layoutHeader    = 0x14
)

// 矩形编码。
const (
	encRaw          = 0
	encZlib         = 6
	encZRLE         = 16
	encMedia        = 1010         // 0x3f2，高性能模式的媒体流协商
	encAdaptive     = mvs.Encoding // 0x3f3，即 1011
	encCursorPos    = 1100
	encDisplayInfo  = 1101
	encRekey        = 1103
	encCursorImage  = 1104
	encLayout       = 1105
	encVendorKeysym = 1107
	encKeyboardSrc  = 1109
	encDesktopSize  = -223
	encLastRect     = -224
)

// ServerInit 的 flags。
const (
	flagObserveOnly = 0x01
	flagNoCapture   = 0x08
)

type ServerInit struct {
	Width, Height uint16
	Name          string
	Flags         uint32
	Commands      [16]byte // Mac 接受的客户端消息类型位图。
}

// Accepts 判断 Mac 是否接受该类型的客户端消息；类型 t 对应第 t/8 字节的第 7-t%8 位。
func (s ServerInit) Accepts(messageType byte) bool {
	return s.Commands[messageType/8]&(0x80>>(messageType%8)) != 0
}

type Layout struct {
	PointsWidth, PointsHeight int
	PixelWidth, PixelHeight   int
	CurrentDisplay            uint32 // 布局正文 +0x0a，0xffffffff 表示全部显示器。
	// Flags 位于布局正文 +0x0e。实测位 0：虚拟显示器；位 1：可在虚拟和物理显示器之间切换；
	// 位 2：在控制台上；位 3：登录窗口的锁屏；位 4：登录窗口。
	Flags uint32
	// Scale 是当前显示器记录里 +0x08 的服务端缩放系数（当前显示器为 0xffffffff 或找不到时取第一条）。
	// 不在 (0, 1] 或不是有限数时为 1。
	Scale float64
	// Displays 是布局里的显示器记录，按 Mac 给出的顺序。
	Displays []Display
}

// Display 是布局里的一条显示器记录。
type Display struct {
	ID      uint32
	Density float64         // 1 或 2；Mac 查不到时为 0
	Scale   float64         // 与 Layout.Scale 相同的规则：不在 (0,1] 时为 1
	Points  image.Rectangle // 逻辑边界（点），由 (top,left,bottom,right) 转成 image.Rect(left, top, right, bottom)
	Pixels  image.Rectangle // 像素边界，同上
	Main    bool            // 标志位 0
	Mirror  bool            // 标志位 1
}

type CursorImage struct {
	CacheID                   uint32
	Store                     bool        // true：带像素，存入缓存；false：选择已缓存的形状。
	HotX, HotY, Width, Height int         // 热点和尺寸的单位都是点。
	Image                     *image.RGBA // 仅成功解码的 STORE 有图像。
}

// Update 描述一条服务端消息带来的变化。
type Update struct {
	Rects      []image.Rectangle // 本次写入了像素的区域
	Layout     *Layout           // 本次收到的最后一个显示布局，没有则为 nil
	Resized    bool              // 帧缓冲大小变了
	Bell       bool
	MiscStatus []uint16 // 本次收到的 MiscStatus 命令
	// CursorPos 是本条消息里最后一个光标位置矩形（编码 1100）的坐标，没有则为 nil。
	// 这是 Mac 回报的指针位置，单位为帧缓冲像素。
	CursorPos *image.Point
	// Cursors 是本条消息里的光标图像矩形（编码 1104）。
	Cursors []CursorImage
	// Pasteboard 是本条消息带来的 Mac 剪贴板文本（0x1f），没有则为 nil。
	// 内容里没有文本时指向空串；超过上限时为 nil，同时 PasteboardTooLarge 为真。
	Pasteboard         *string
	PasteboardTooLarge bool
	// PasteboardArchive 是 0x1f 解压后的原始归档。没有归档、rawSize 为 0 或归档超限丢弃时为 nil。
	// 仅文本超过 1 MB 时，仍保留未超过压缩及解压大小限制的归档。
	PasteboardArchive []byte
	// PasteboardPNG 是本条剪贴板消息中的 PNG 图片；没有可用图片时为 nil。
	PasteboardPNG []byte
	// Media 是本条消息里的 1010 矩形回复（仅高性能会话），按到达顺序。
	Media []hpmedia.Reply
	// FileCopy 是本条消息里的 0x22 文件传输消息，按到达顺序。
	FileCopy []FileCopyMessage
}

// Session 是已建立的屏幕共享会话。ReadUpdate 只能在一个 goroutine 里调用；
// 发送方法由互斥锁保护，可以从其他 goroutine 调用。
type Session struct {
	noFramebufferRequests bool
	info                  ServerInit
	fbMu                  sync.RWMutex // 只保护帧缓冲指针的读取和替换，不锁像素解码或网络收发。
	fb                    *image.RGBA
	br                    *bufio.Reader // 记录层之上的读取端

	mu sync.Mutex // 保护 w
	w  *record.Writer

	zin *zlibInput
	zr  io.ReadCloser

	// dec 仅在 Adaptive 会话里非 nil。此时 fb 始终是 dec.Image()，与解码器共享内存：
	// Raw/zlib 矩形和 0x3f3 瓦片画在同一块帧缓冲上，"复制前一个/上方瓦片"才能读到 Raw 写入的像素。
	// 解码、像素写入和 Framebuffer() 的像素访问都在读 goroutine 里进行，不需要额外加锁。
	dec *mvs.Decoder

	// hp 为真表示高性能会话：画面走 UDP+SRTP，RFB 里的画面矩形只按长度跳过。
	hp bool

	// virtual 为真表示虚拟显示器会话：标准 RFB 画面，开场发过 0x1d，允许会话中途再发 0x1d。
	virtual bool

	// scaleBits 是生效的服务端缩放系数（math.Float64bits）。读 goroutine 写，发送方法读；0 表示未设置，按 1 处理。
	scaleBits atomic.Uint64
}

// scale 返回生效的服务端缩放系数，未收到布局时为 1。
func (s *Session) scale() float64 {
	f := math.Float64frombits(s.scaleBits.Load())
	if !validScale(f) {
		return 1
	}
	return f
}

func validScale(f float64) bool { return f > 0 && f <= 1 } // NaN 和 Inf 都不满足。

// SetServerScaling 请求 Mac 按 factor（0 < factor ≤ 1）缩小画面后再编码。可从其他 goroutine 调用。
// 生效以随后的显示布局为准。
func (s *Session) SetServerScaling(factor float64) error {
	if !validScale(factor) {
		return fmt.Errorf("缩放系数 %v 不在 (0, 1] 内", factor)
	}
	if !s.ServerInit().Accepts(0x08) {
		return errors.New("服务端不接受 SetServerScaling 0x08")
	}
	msg := make([]byte, 10)
	msg[0] = 0x08
	binary.BigEndian.PutUint64(msg[2:], math.Float64bits(factor))
	return s.send(msg)
}

// SetDisplay 选择一块物理显示器；all 为真时选全部显示器组合（id 被忽略，发 0）。可从其他 goroutine 调用。
// 生效以随后的显示布局为准。
func (s *Session) SetDisplay(all bool, id uint32) error {
	if !s.ServerInit().Accepts(0x0d) {
		return errors.New("服务端不接受 SetDisplay 0x0d")
	}
	msg := make([]byte, 8)
	msg[0] = 0x0d
	if all {
		msg[1] = 1
		id = 0
	}
	binary.BigEndian.PutUint32(msg[4:], id)
	return s.send(msg)
}

// Options 是建立会话的可选项，零值即现有行为（无损 zlib）。
type Options struct {
	// Adaptive 为真时在 SetEncodings 里把 0x3f3 放在 zlib 之前，Mac 改用有损的 Adaptive 画面。
	Adaptive bool
	// HighPerformance 为真时协商高性能模式（SetDisplayConfiguration + 1010 编码），与 Adaptive 互斥。
	HighPerformance bool
	// HEVC 为真时高性能媒体流选用 HEVC；默认使用 H.264。
	HEVC bool
	// VirtualDisplay 为真时在标准（Adaptive）会话开头先发 SetDisplayConfiguration（0x1d）建一块虚拟显示器，
	// 之后可用 SendDisplayConfiguration 改分辨率。画面仍走 RFB 帧缓冲，与 HighPerformance 互斥，调用方应同时设置 Adaptive。
	VirtualDisplay bool
	// NoFramebufferRequests 保留标准握手，但收到布局后不请求画面。
	NoFramebufferRequests bool
}

// Connect 完成版本握手、类型 33 认证和会话建立。服务端没提供 33 时返回错误。
func Connect(rw io.ReadWriter, username, password string) (*Session, error) {
	return ConnectWith(rw, username, password, Options{})
}

// ConnectWith 与 Connect 相同，但可以指定会话选项。
func ConnectWith(rw io.ReadWriter, username, password string, opts Options) (*Session, error) {
	types, err := rfb.Handshake(rw)
	if err != nil {
		return nil, err
	}
	if !containsByte(types, rfb.SecurityAppleRSA) {
		return nil, errors.New("服务端未提供认证类型 33")
	}
	result, err := rsa1.Authenticate(rw, username, password)
	if err != nil {
		return nil, err
	}
	return StartWith(rw, result.WrapKey, opts)
}

func containsByte(list []byte, b byte) bool {
	for _, v := range list {
		if v == b {
			return true
		}
	}
	return false
}

func (s *Session) ServerInit() ServerInit { return s.info }

// Framebuffer 返回当前帧缓冲。其他 goroutine 可以查询尺寸，但不能与 ReadUpdate 同时访问像素。
func (s *Session) Framebuffer() *image.RGBA {
	s.fbMu.RLock()
	defer s.fbMu.RUnlock()
	return s.fb
}

func checkDimensions(what string, w, h int) error {
	if w < 1 || w > maxDimension || h < 1 || h > maxDimension {
		return fmt.Errorf("%s尺寸 %d×%d 超出范围 1..%d", what, w, h, maxDimension)
	}
	return nil
}

// Start 从 ClientInit 开始建立会话（认证已完成）。
func Start(rw io.ReadWriter, wrapKey [16]byte) (*Session, error) {
	return StartWith(rw, wrapKey, Options{})
}

// StartWith 与 Start 相同，但可以指定会话选项。
func StartWith(rw io.ReadWriter, wrapKey [16]byte, opts Options) (*Session, error) {
	if opts.HighPerformance && opts.Adaptive {
		return nil, errors.New("HighPerformance 与 Adaptive 不能同时使用")
	}
	if opts.HighPerformance && opts.VirtualDisplay {
		return nil, errors.New("HighPerformance 与 VirtualDisplay 不能同时使用")
	}
	// 明文阶段和记录层共用同一个 bufio.Reader，避免已缓冲的记录数据丢失。
	plain := bufio.NewReader(rw)
	if _, err := rw.Write([]byte{0x81}); err != nil {
		return nil, fmt.Errorf("发送 ClientInit：%w", err)
	}
	info, err := readServerInit(plain)
	if err != nil {
		return nil, err
	}
	if info.Flags&flagObserveOnly != 0 {
		return nil, errors.New("服务端只允许观察（ServerInit flags 带 0x01）")
	}
	if info.Flags&flagNoCapture != 0 {
		return nil, errors.New("服务端不允许截屏（ServerInit flags 带 0x08）")
	}
	if _, err := rw.Write(buildPrelude()); err != nil {
		return nil, fmt.Errorf("发送明文 prelude：%w", err)
	}
	if opts.HighPerformance && (!info.Accepts(0x1c) || !info.Accepts(0x1d)) {
		return nil, errors.New("Mac 不支持高性能模式") //nolint:staticcheck // Mac 是专有名词。
	}
	if opts.VirtualDisplay && !info.Accepts(0x1d) {
		return nil, errors.New("Mac 不支持虚拟显示器") //nolint:staticcheck // Mac 是专有名词。
	}
	key, iv, err := readRekey(plain, wrapKey)
	if err != nil {
		return nil, err
	}
	s := &Session{
		noFramebufferRequests: opts.NoFramebufferRequests,
		info:                  info,
		fb:                    image.NewRGBA(image.Rect(0, 0, int(info.Width), int(info.Height))),
		br:                    bufio.NewReader(record.NewReader(plain, key, iv)),
		w:                     record.NewWriter(rw, key, iv),
		hp:                    opts.HighPerformance,
		virtual:               opts.VirtualDisplay,
	}
	if s.hp {
		// 高性能会话不发 SetPixelFormat，第一个布局到达后才发（见 arm）。
		m := hpmedia.OpeningMode
		if err := s.send(hpmedia.DisplayConfiguration(m[0], m[1], m[2], m[3], false)); err != nil {
			return nil, fmt.Errorf("发送 SetDisplayConfiguration：%w", err)
		}
		if err := s.ResendEncodings(); err != nil {
			return nil, err
		}
		return s, nil
	}
	if s.virtual {
		// 虚拟显示器会话：先发开场 0x1d（非 dynamic），再照常发 SetPixelFormat 和 SetEncodings。
		m := hpmedia.OpeningMode
		if err := s.send(hpmedia.DisplayConfiguration(m[0], m[1], m[2], m[3], false)); err != nil {
			return nil, fmt.Errorf("发送 SetDisplayConfiguration：%w", err)
		}
	}
	if opts.Adaptive {
		s.dec = mvs.NewDecoder()
		s.dec.Resize(int(info.Width), int(info.Height))
		s.fb = s.dec.Image()
	}
	if err := s.send(buildSetPixelFormat()); err != nil {
		return nil, fmt.Errorf("发送 SetPixelFormat：%w", err)
	}
	if err := s.send(buildSetEncodings(opts.Adaptive)); err != nil {
		return nil, fmt.Errorf("发送 SetEncodings：%w", err)
	}
	return s, nil
}

// SendMediaConfiguration 发送已构造好的 0x1c 消息，不记录内容。
func (s *Session) SendMediaConfiguration(msg []byte) error {
	if !s.info.Accepts(0x1c) {
		return errors.New("服务端不接受媒体流协商 0x1c")
	}
	return s.send(msg)
}

// SendDisplayConfiguration 发送已构造好的 0x1d 消息（会话中途请求新的显示尺寸），不记录内容。
// 只能在高性能会话或虚拟显示器会话里调用。
func (s *Session) SendDisplayConfiguration(msg []byte) error {
	if !s.hp && !s.virtual {
		return errors.New("只有高性能会话和虚拟显示器会话可以发送显示配置")
	}
	if !s.info.Accepts(0x1d) {
		return errors.New("服务端不接受显示配置 0x1d")
	}
	return s.send(msg)
}

// ResendEncodings 重发高性能会话的 SetEncodings（1010 在首位）。Apple 的查看器在每次收到应答后重发同一列表。
func (s *Session) ResendEncodings() error {
	if !s.hp {
		return errors.New("只有高性能会话可以重发 SetEncodings")
	}
	if err := s.send(buildSetEncodingsHP()); err != nil {
		return fmt.Errorf("发送 SetEncodings：%w", err)
	}
	return nil
}

func (s *Session) send(msg []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.WriteMessage(msg)
}

func readServerInit(r io.Reader) (ServerInit, error) {
	var head [24]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return ServerInit{}, fmt.Errorf("读取 ServerInit：%w", noEOF(err))
	}
	var info ServerInit
	info.Width = binary.BigEndian.Uint16(head[0:2])
	info.Height = binary.BigEndian.Uint16(head[2:4])
	if err := checkDimensions("ServerInit", int(info.Width), int(info.Height)); err != nil {
		return ServerInit{}, err
	}
	nameLen := binary.BigEndian.Uint32(head[20:24])
	if nameLen > maxNameField {
		return ServerInit{}, fmt.Errorf("ServerInit 名字字段长度 %d 超过上限 %d", nameLen, maxNameField)
	}
	field := make([]byte, nameLen)
	if _, err := io.ReadFull(r, field); err != nil {
		return ServerInit{}, fmt.Errorf("读取 ServerInit 名字：%w", noEOF(err))
	}
	if len(field) >= 22 && field[0] == 0 && field[1] == 0 {
		info.Flags = binary.BigEndian.Uint32(field[2:6])
		copy(info.Commands[:], field[6:22])
		field = field[22:]
	}
	info.Name = string(field)
	return info, nil
}

func noEOF(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

func buildPrelude() []byte {
	p := make([]byte, 0, 98)
	viewer := make([]byte, 66)
	viewer[0] = 0x21
	binary.BigEndian.PutUint16(viewer[2:], 62)
	binary.BigEndian.PutUint16(viewer[4:], 1)
	for i, v := range []uint32{2, 6, 1, 0, 26, 6, 2} {
		binary.BigEndian.PutUint32(viewer[6+4*i:], v)
	}
	viewer[34] = 0xB0
	viewer[36] = 0x0C
	viewer[37] = 0x03
	viewer[38] = 0x90
	viewer[44] = 0x40
	p = append(p, viewer...)
	p = append(p, 0x0a, 0x00, 0x00, 0x01)
	p = append(p, 0x15, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00)
	p = append(p, 0x12, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01)
	p = append(p, 0x12, 0x00, 0x00, 0x02, 0x00, 0x01, 0x00, 0x00)
	return p
}

func buildSetPixelFormat() []byte {
	return []byte{
		0, 0, 0, 0,
		32, 24, 0, 1,
		0, 255, 0, 255, 0, 255,
		16, 8, 0,
		0, 0, 0,
	}
}

// buildSetEncodingsHP 是高性能会话的列表：1010 在首位，其余同标准模式的非 Adaptive 列表。
func buildSetEncodingsHP() []byte {
	return buildEncodingList(append([]int32{encMedia}, baseEncodings(false)...))
}

func baseEncodings(adaptive bool) []int32 {
	encodings := []int32{encRaw, encCursorPos, encDisplayInfo, encRekey, encCursorImage, encLayout,
		encVendorKeysym, encKeyboardSrc, encDesktopSize, encLastRect}
	if adaptive {
		// Mac 取列表里第一个画面编码；zlib 仍保留作无损编码。
		encodings = append(encodings, encAdaptive)
	}
	return append(encodings, encZlib)
}

func buildSetEncodings(adaptive bool) []byte {
	return buildEncodingList(baseEncodings(adaptive))
}

func buildEncodingList(encodings []int32) []byte {
	msg := make([]byte, 4, 4+4*len(encodings))
	msg[0] = 2
	binary.BigEndian.PutUint16(msg[2:], uint16(len(encodings)))
	for _, e := range encodings {
		msg = binary.BigEndian.AppendUint32(msg, uint32(e))
	}
	return msg
}

// readRekey 在明文阶段读取消息，直到收到 0x44f rekey。
func readRekey(r *bufio.Reader, wrapKey [16]byte) (key, iv [16]byte, err error) {
	for {
		t, err := r.ReadByte()
		if err != nil {
			return key, iv, fmt.Errorf("等待 rekey：%w", noEOF(err))
		}
		switch t {
		case 0x02:
		case 0x14:
			if _, _, err := readMiscStatus(r); err != nil {
				return key, iv, err
			}
		case 0x00:
			var head [3]byte
			if _, err := io.ReadFull(r, head[:]); err != nil {
				return key, iv, fmt.Errorf("读取 FramebufferUpdate：%w", noEOF(err))
			}
			count := binary.BigEndian.Uint16(head[1:])
			if count == 0 {
				continue
			}
			rect, err := readRectHeader(r)
			if err != nil {
				return key, iv, err
			}
			if rect.encoding != encRekey || count != 1 {
				return key, iv, fmt.Errorf("明文阶段收到非 rekey 的矩形（编码 %d，数量 %d）", rect.encoding, count)
			}
			var body [record.RekeyLength]byte
			if _, err := io.ReadFull(r, body[:]); err != nil {
				return key, iv, fmt.Errorf("读取 rekey：%w", noEOF(err))
			}
			_, key, iv, err = record.UnwrapRekey(wrapKey[:], body[:])
			return key, iv, err
		default:
			return key, iv, fmt.Errorf("明文阶段收到未知消息类型 0x%02x（%d）", t, t)
		}
	}
}

// readMiscStatus 读取 MiscStatus（类型字节已读），返回命令（正文不足 4 字节时 ok 为 false）。
func readMiscStatus(r io.Reader) (command uint16, ok bool, err error) {
	var head [3]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, false, fmt.Errorf("读取 MiscStatus：%w", noEOF(err))
	}
	length := int(binary.BigEndian.Uint16(head[1:]))
	if length > maxMiscStatus {
		return 0, false, fmt.Errorf("MiscStatus 长度 %d 超过上限", length)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, false, fmt.Errorf("读取 MiscStatus 正文：%w", noEOF(err))
	}
	if length >= 4 {
		return binary.BigEndian.Uint16(body[2:4]), true, nil
	}
	return 0, false, nil
}

type rectHeader struct {
	x, y, w, h int
	encoding   int32
}

func readRectHeader(r io.Reader) (rectHeader, error) {
	var b [12]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return rectHeader{}, fmt.Errorf("读取矩形头：%w", noEOF(err))
	}
	return rectHeader{
		x: int(binary.BigEndian.Uint16(b[0:])), y: int(binary.BigEndian.Uint16(b[2:])),
		w: int(binary.BigEndian.Uint16(b[4:])), h: int(binary.BigEndian.Uint16(b[6:])),
		encoding: int32(binary.BigEndian.Uint32(b[8:])),
	}, nil
}

func discard(r io.Reader, n int64) error {
	if _, err := io.CopyN(io.Discard, r, n); err != nil {
		return noEOF(err)
	}
	return nil
}

// ReadUpdate 读取并处理一条服务端消息。只能在一个 goroutine 里调用。
func (s *Session) ReadUpdate() (Update, error) {
	var u Update
	t, err := s.br.ReadByte()
	if err != nil {
		return u, fmt.Errorf("读取服务端消息：%w", err)
	}
	switch t {
	case 0x00:
		return u, s.readFramebufferUpdate(&u)
	case 0x02:
		u.Bell = true
	case 0x03:
		var head [7]byte
		if _, err := io.ReadFull(s.br, head[:]); err != nil {
			return u, fmt.Errorf("读取 ServerCutText：%w", noEOF(err))
		}
		n := binary.BigEndian.Uint32(head[3:])
		if n > maxCutText {
			return u, fmt.Errorf("ServerCutText 长度 %d 超过上限 %d", n, maxCutText)
		}
		if err := discard(s.br, int64(n)); err != nil {
			return u, fmt.Errorf("读取 ServerCutText 正文：%w", err)
		}
	case 0x1f:
		return u, s.readPasteboard(&u)
	case 0x22:
		return u, s.readFileCopy(&u)
	case 0x14:
		command, ok, err := readMiscStatus(s.br)
		if err != nil {
			return u, err
		}
		if ok {
			u.MiscStatus = append(u.MiscStatus, command)
		}
	default:
		return u, fmt.Errorf("未知服务端消息类型 0x%02x（%d）", t, t)
	}
	return u, nil
}

func (s *Session) readFramebufferUpdate(u *Update) error {
	var head [3]byte
	if _, err := io.ReadFull(s.br, head[:]); err != nil {
		return fmt.Errorf("读取 FramebufferUpdate：%w", noEOF(err))
	}
	count := int(binary.BigEndian.Uint16(head[1:]))
loop:
	for i := 0; i < count; i++ {
		rect, err := readRectHeader(s.br)
		if err != nil {
			return err
		}
		if s.hp {
			var done bool
			if done, err = s.readHPRect(rect, u); done {
				if err != nil {
					return err
				}
				continue
			}
		}
		switch rect.encoding {
		case encRaw, encZlib:
			if err := s.readPixels(rect, u); err != nil {
				return err
			}
		case encAdaptive:
			if s.dec == nil {
				return fmt.Errorf("未知矩形编码 %d（0x%x）", rect.encoding, uint32(rect.encoding))
			}
			err = s.readAdaptive(rect, u)
		case encCursorPos:
			u.CursorPos = &image.Point{X: rect.x, Y: rect.y}
		case encDisplayInfo:
			err = s.skipDisplayInfo()
		case encRekey:
			return errors.New("Mac 发起了第二次 rekey，不支持") //nolint:staticcheck // Mac 是专有名词。
		case encCursorImage:
			err = s.readCursorImage(rect, u)
		case encLayout:
			err = s.readLayout(u)
		case encVendorKeysym, encKeyboardSrc:
			err = s.skipLengthPrefixed("键盘相关矩形")
		case encDesktopSize:
			if err = checkDimensions("桌面", rect.w, rect.h); err == nil {
				s.resize(rect.w, rect.h, u)
			}
		case encLastRect:
			break loop
		default:
			return fmt.Errorf("未知矩形编码 %d（0x%x）", rect.encoding, uint32(rect.encoding))
		}
		if err != nil {
			return err
		}
	}
	if u.Layout != nil && !s.noFramebufferRequests {
		return s.arm()
	}
	return nil
}

// readHPRect 处理高性能会话里的画面矩形和 1010 矩形；handled 为假表示交给通用分支。
func (s *Session) readHPRect(rect rectHeader, u *Update) (handled bool, err error) {
	switch rect.encoding {
	case encMedia:
		var b [2]byte
		if _, err := io.ReadFull(s.br, b[:]); err != nil {
			return true, fmt.Errorf("读取 1010 长度：%w", noEOF(err))
		}
		// u16 长度最大 65535，天然不超过 64 KiB 上限。
		body := make([]byte, binary.BigEndian.Uint16(b[:]))
		if _, err := io.ReadFull(s.br, body); err != nil {
			return true, fmt.Errorf("读取 1010 正文：%w", noEOF(err))
		}
		reply, err := hpmedia.ParseReply(body)
		if err != nil {
			return true, err
		}
		u.Media = append(u.Media, reply)
		return true, nil
	case encRaw:
		if rect.w > maxDimension || rect.h > maxDimension {
			return true, fmt.Errorf("矩形 Raw 尺寸 %d×%d 超出范围", rect.w, rect.h)
		}
		if err := discard(s.br, int64(rect.w)*int64(rect.h)*4); err != nil {
			return true, fmt.Errorf("跳过 Raw 矩形：%w", err)
		}
		return true, nil
	case encZlib, encZRLE, encAdaptive:
		var b [4]byte
		if _, err := io.ReadFull(s.br, b[:]); err != nil {
			return true, fmt.Errorf("读取画面矩形长度：%w", noEOF(err))
		}
		n := binary.BigEndian.Uint32(b[:])
		if n > maxZlibBody {
			return true, fmt.Errorf("画面矩形正文长度 %d 超过上限 %d", n, maxZlibBody)
		}
		if err := discard(s.br, int64(n)); err != nil {
			return true, fmt.Errorf("跳过画面矩形：%w", err)
		}
		return true, nil
	}
	return false, nil
}

// readAdaptive 读取一个 0x3f3 矩形并交给解码器画到共享帧缓冲上。
func (s *Session) readAdaptive(rect rectHeader, u *Update) error {
	var b [4]byte
	if _, err := io.ReadFull(s.br, b[:]); err != nil {
		return fmt.Errorf("读取 Adaptive 长度：%w", noEOF(err))
	}
	n := binary.BigEndian.Uint32(b[:])
	if n > maxAdaptiveBody {
		return fmt.Errorf("0x3f3 正文长度 %d 超过上限 %d", n, maxAdaptiveBody)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(s.br, body); err != nil {
		return fmt.Errorf("读取 Adaptive 正文：%w", noEOF(err))
	}
	drew, err := s.dec.Decode(rect.x, rect.y, rect.w, rect.h, body)
	if err != nil {
		return fmt.Errorf("解码 Adaptive 矩形：%w", err)
	}
	if drew {
		u.Rects = append(u.Rects, image.Rect(rect.x, rect.y, rect.x+rect.w, rect.y+rect.h))
	}
	return nil
}

func (s *Session) skipDisplayInfo() error {
	var b [10]byte
	if _, err := io.ReadFull(s.br, b[:]); err != nil {
		return fmt.Errorf("读取 DisplayInfo：%w", noEOF(err))
	}
	n := int(binary.BigEndian.Uint16(b[8:]))
	if n > maxDisplayInfo {
		return fmt.Errorf("DisplayInfo 显示器数量 %d 超过上限 %d", n, maxDisplayInfo)
	}
	if err := discard(s.br, int64(n)*28); err != nil {
		return fmt.Errorf("读取 DisplayInfo 正文：%w", err)
	}
	return nil
}

func (s *Session) readCursorImage(rect rectHeader, u *Update) error {
	var b [8]byte
	if _, err := io.ReadFull(s.br, b[:]); err != nil {
		return fmt.Errorf("读取光标图像：%w", noEOF(err))
	}
	n := binary.BigEndian.Uint32(b[4:])
	if n > maxCursorBody {
		return fmt.Errorf("光标图像长度 %d 超过上限 %d", n, maxCursorBody)
	}
	cursor := CursorImage{
		CacheID: binary.BigEndian.Uint32(b[:4]), Store: n > 0,
		HotX: rect.x, HotY: rect.y, Width: rect.w, Height: rect.h,
	}
	if cursor.Store {
		body := make([]byte, n)
		if _, err := io.ReadFull(s.br, body); err != nil {
			return fmt.Errorf("读取光标图像正文：%w", noEOF(err))
		}
		cursor.Image = decodeCursor(body, rect.w, rect.h)
	}
	u.Cursors = append(u.Cursors, cursor)
	return nil
}

func decodeCursor(body []byte, width, height int) *image.RGBA {
	if width == 0 || height == 0 || width > 512 || height > 512 {
		return nil
	}
	reader, err := zlib.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	defer func() { _ = reader.Close() }()
	pixels := width * height
	data := make([]byte, 5*pixels)
	// 每个形状只做了同步刷新，读足两个平面即可，不等流结束。
	if _, err := io.ReadFull(reader, data); err != nil {
		return nil
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for index, alpha := range data[4*pixels:] {
		offset := 4 * index
		img.Pix[offset] = byte(uint16(data[offset+2]) * uint16(alpha) / 255)
		img.Pix[offset+1] = byte(uint16(data[offset+1]) * uint16(alpha) / 255)
		img.Pix[offset+2] = byte(uint16(data[offset]) * uint16(alpha) / 255)
		img.Pix[offset+3] = alpha
	}
	return img
}

func (s *Session) skipLengthPrefixed(what string) error {
	var b [2]byte
	if _, err := io.ReadFull(s.br, b[:]); err != nil {
		return fmt.Errorf("读取%s：%w", what, noEOF(err))
	}
	if err := discard(s.br, int64(binary.BigEndian.Uint16(b[:]))); err != nil {
		return fmt.Errorf("读取%s正文：%w", what, err)
	}
	return nil
}

func (s *Session) resize(w, h int, u *Update) {
	s.fbMu.Lock()
	defer s.fbMu.Unlock()
	if s.fb.Bounds().Dx() == w && s.fb.Bounds().Dy() == h {
		return
	}
	if s.dec != nil {
		// 解码器的量化表和缓存保留，与 Mac 一致。
		s.dec.Resize(w, h)
		s.fb = s.dec.Image()
	} else {
		s.fb = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	u.Resized = true
}

func (s *Session) readLayout(u *Update) error {
	var lb [2]byte
	if _, err := io.ReadFull(s.br, lb[:]); err != nil {
		return fmt.Errorf("读取显示布局：%w", noEOF(err))
	}
	length := int(binary.BigEndian.Uint16(lb[:]))
	if length < layoutHeader {
		return fmt.Errorf("显示布局长度 %d 小于 %d", length, layoutHeader)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(s.br, body); err != nil {
		return fmt.Errorf("读取显示布局正文：%w", noEOF(err))
	}
	displays := int(binary.BigEndian.Uint16(body[0x12:]))
	if displays < 1 || displays > maxDisplays {
		return fmt.Errorf("显示布局显示器数量 %d 不在 1..%d", displays, maxDisplays)
	}
	if length < layoutHeader+displays*displayRecord {
		return fmt.Errorf("显示布局长度 %d 不足以容纳 %d 个显示器", length, displays)
	}
	l := &Layout{
		PointsWidth:    int(binary.BigEndian.Uint16(body[2:])),
		PointsHeight:   int(binary.BigEndian.Uint16(body[4:])),
		PixelWidth:     int(binary.BigEndian.Uint16(body[6:])),
		PixelHeight:    int(binary.BigEndian.Uint16(body[8:])),
		CurrentDisplay: binary.BigEndian.Uint32(body[0x0a:]),
		Flags:          binary.BigEndian.Uint32(body[0x0e:]),
	}
	l.Displays = parseDisplays(body[layoutHeader:], displays)
	l.Scale = layoutScale(l.Displays, l.CurrentDisplay)
	s.scaleBits.Store(math.Float64bits(l.Scale))
	if l.PixelWidth != 0 && l.PixelHeight != 0 {
		if err := checkDimensions("显示布局像素", l.PixelWidth, l.PixelHeight); err != nil {
			return err
		}
		s.resize(l.PixelWidth, l.PixelHeight, u)
	}
	u.Layout = l
	return nil
}

// parseDisplays 解析 n 条显示器记录。边界是 (top, left, bottom, right) 四个 u16。
func parseDisplays(record []byte, n int) []Display {
	rect := func(b []byte) image.Rectangle {
		return image.Rect(int(binary.BigEndian.Uint16(b[2:])), int(binary.BigEndian.Uint16(b[0:])),
			int(binary.BigEndian.Uint16(b[6:])), int(binary.BigEndian.Uint16(b[4:])))
	}
	out := make([]Display, n)
	for i := range out {
		r := record[i*displayRecord:]
		flags := binary.BigEndian.Uint32(r[0x24:])
		scale := math.Float64frombits(binary.BigEndian.Uint64(r[0x08:]))
		if !validScale(scale) {
			scale = 1
		}
		out[i] = Display{
			ID:      binary.BigEndian.Uint32(r[0x10:]),
			Density: math.Float64frombits(binary.BigEndian.Uint64(r[0x00:])),
			Scale:   scale,
			Points:  rect(r[0x14:]),
			Pixels:  rect(r[0x1c:]),
			Main:    flags&1 != 0,
			Mirror:  flags&2 != 0,
		}
	}
	return out
}

// layoutScale 取当前显示器的缩放系数；当前为 0xffffffff 或找不到时取第一条。
func layoutScale(displays []Display, current uint32) float64 {
	pick := 0
	if current != 0xffffffff {
		for i, d := range displays {
			if d.ID == current {
				pick = i
				break
			}
		}
	}
	return displays[pick].Scale
}

// arm 在收到显示布局后开启服务端推送，并请求一次完整画面。
func (s *Session) arm() error {
	b := s.Framebuffer().Bounds()
	w, h := uint16(b.Dx()), uint16(b.Dy())
	if s.hp {
		return s.armHP()
	}
	auto := make([]byte, 16)
	auto[0] = 0x09
	binary.BigEndian.PutUint16(auto[2:], 1)
	binary.BigEndian.PutUint16(auto[12:], w)
	binary.BigEndian.PutUint16(auto[14:], h)
	if err := s.send(auto); err != nil {
		return fmt.Errorf("发送 AutoFrameBufferUpdate：%w", err)
	}
	req := make([]byte, 10)
	req[0] = 0x03
	binary.BigEndian.PutUint16(req[6:], w)
	binary.BigEndian.PutUint16(req[8:], h)
	if err := s.send(req); err != nil {
		return fmt.Errorf("发送 FramebufferUpdateRequest：%w", err)
	}
	return nil
}

// armHP 是高性能会话的 arm：先 SetPixelFormat，再以 1 秒间隔 arm 一个像素并轮询一个像素。
// 画面走媒体流，RFB 只留一个像素的请求，让 Mac 不持有对已变化显示器的旧请求。
func (s *Session) armHP() error {
	if err := s.send(buildSetPixelFormat()); err != nil {
		return fmt.Errorf("发送 SetPixelFormat：%w", err)
	}
	auto := make([]byte, 16)
	auto[0] = 0x09
	binary.BigEndian.PutUint16(auto[2:], 1)
	binary.BigEndian.PutUint32(auto[4:], 1_000_000)
	binary.BigEndian.PutUint16(auto[12:], 1)
	binary.BigEndian.PutUint16(auto[14:], 1)
	if err := s.send(auto); err != nil {
		return fmt.Errorf("发送 AutoFrameBufferUpdate：%w", err)
	}
	req := make([]byte, 10)
	req[0], req[1] = 0x03, 1
	binary.BigEndian.PutUint16(req[6:], 1)
	binary.BigEndian.PutUint16(req[8:], 1)
	if err := s.send(req); err != nil {
		return fmt.Errorf("发送 FramebufferUpdateRequest：%w", err)
	}
	return nil
}

// readPixels 读取 Raw 或 zlib 矩形并写入帧缓冲。逐行读取，避免按网络给的尺寸一次分配大块内存。
func (s *Session) readPixels(rect rectHeader, u *Update) error {
	if rect.w == 0 || rect.h == 0 {
		return nil
	}
	fb := s.Framebuffer()
	bounds := fb.Bounds()
	if rect.x+rect.w > bounds.Dx() || rect.y+rect.h > bounds.Dy() {
		return fmt.Errorf("矩形 (%d,%d,%d,%d) 超出帧缓冲 %d×%d",
			rect.x, rect.y, rect.w, rect.h, bounds.Dx(), bounds.Dy())
	}
	var src io.Reader = s.br
	if rect.encoding == encZlib {
		var err error
		if src, err = s.zlibSource(); err != nil {
			return err
		}
	}
	row := make([]byte, rect.w*4)
	for y := 0; y < rect.h; y++ {
		if _, err := io.ReadFull(src, row); err != nil {
			return fmt.Errorf("读取像素（编码 %d）：%w", rect.encoding, noEOF(err))
		}
		dst := fb.Pix[fb.PixOffset(rect.x, rect.y+y):]
		for i := 0; i < rect.w*4; i += 4 {
			dst[i], dst[i+1], dst[i+2], dst[i+3] = row[i+2], row[i+1], row[i], 255
		}
	}
	u.Rects = append(u.Rects, image.Rect(rect.x, rect.y, rect.x+rect.w, rect.y+rect.h))
	return nil
}

// zlibSource 把本矩形的压缩正文追加到输入缓冲区，并返回整个会话共用的 zlib 解压流。
func (s *Session) zlibSource() (io.Reader, error) {
	var b [4]byte
	if _, err := io.ReadFull(s.br, b[:]); err != nil {
		return nil, fmt.Errorf("读取 zlib 长度：%w", noEOF(err))
	}
	n := binary.BigEndian.Uint32(b[:])
	if n > maxZlibBody {
		return nil, fmt.Errorf("zlib 正文长度 %d 超过上限 %d", n, maxZlibBody)
	}
	if s.zin == nil {
		s.zin = &zlibInput{}
	}
	if _, err := io.CopyN(s.zin, s.br, int64(n)); err != nil {
		return nil, fmt.Errorf("读取 zlib 正文：%w", noEOF(err))
	}
	if s.zr == nil {
		zr, err := zlib.NewReader(s.zin)
		if err != nil {
			return nil, fmt.Errorf("初始化 zlib：%w", err)
		}
		s.zr = zr
	}
	return s.zr, nil
}

// errZlibStarved 表示输入缓冲区读空而解压还没结束。
var errZlibStarved = errors.New("zlib 压缩数据不完整")

// zlibInput 是 zlib 流的输入缓冲区。
//
// compress/flate 一旦从底层读到错误（包括 io.EOF）就永久保留，之后所有读取都失败。
// 所以读空时不能返回 io.EOF，而是返回 errZlibStarved。Mac 在每个矩形末尾 sync flush，
// 解出 w*h*4 字节所需的数据必然已在缓冲区里，读空只可能是数据不完整，此时会话本就不可再用。
// 实现 io.ByteReader，使 flate 不再额外套 bufio 提前读走数据。
type zlibInput struct {
	buf []byte
	pos int
}

func (z *zlibInput) Write(p []byte) (int, error) {
	// 先丢弃已读过的数据，避免长时间会话中缓冲区不断增长。
	if z.pos > 0 {
		z.buf = z.buf[:copy(z.buf, z.buf[z.pos:])]
		z.pos = 0
	}
	z.buf = append(z.buf, p...)
	return len(p), nil
}

func (z *zlibInput) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if z.pos == len(z.buf) {
		return 0, errZlibStarved
	}
	n := copy(p, z.buf[z.pos:])
	z.pos += n
	return n, nil
}

func (z *zlibInput) ReadByte() (byte, error) {
	if z.pos == len(z.buf) {
		return 0, errZlibStarved
	}
	b := z.buf[z.pos]
	z.pos++
	return b, nil
}
