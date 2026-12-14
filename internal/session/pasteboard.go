package session

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// 剪贴板的长度上限。做成变量只是为了让测试能调小，运行时不会修改。
var (
	maxPasteboardCompressed int64 = 16 << 20 // 压缩后大小
	maxPasteboardArchive    int64 = 16 << 20 // 解压后大小
	maxPasteboardText             = 1 << 20  // 文本（UTF-8 字节）
)

const (
	pasteboardTextFlavor = "public.utf8-plain-text"
	// 归档里一个 flavor 至少占 16 字节（名字长度、保留、tag 数、数据长度），一个 tag 至少占 8 字节。
	minFlavorSize = 16
	minTagSize    = 8
)

// FetchPasteboard 请求 Mac 的剪贴板内容，Mac 稍后用 0x1f 回复。可从其他 goroutine 调用。
func (s *Session) FetchPasteboard() error {
	if err := s.checkPasteboardAccepted(); err != nil {
		return err
	}
	return s.send([]byte{0x0b, 0, 0, 0, 0, 0, 0, 0})
}

// SendPasteboardText 把 text 放到 Mac 的剪贴板上；空串清空它。可从其他 goroutine 调用。
func (s *Session) SendPasteboardText(text string) error {
	if err := s.checkPasteboardAccepted(); err != nil {
		return err
	}
	if len(text) > maxPasteboardText {
		return fmt.Errorf("剪贴板文本长度 %d 超过上限 %d", len(text), maxPasteboardText)
	}
	// 空文本是一个没有 flavor 的 item，Mac 据此清空剪贴板。
	archive := binary.BigEndian.AppendUint32(nil, 0)
	if text != "" {
		archive = binary.BigEndian.AppendUint32(nil, 1)
		archive = binary.BigEndian.AppendUint32(archive, uint32(len(pasteboardTextFlavor)))
		archive = append(archive, pasteboardTextFlavor...)
		archive = binary.BigEndian.AppendUint32(archive, 0) // 保留
		archive = binary.BigEndian.AppendUint32(archive, 0) // tag 数
		archive = binary.BigEndian.AppendUint32(archive, uint32(len(text)))
		archive = append(archive, text...)
	}
	// 每条剪贴板是独立的 zlib 流，只 sync flush，不结束。
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	if _, err := zw.Write(archive); err != nil {
		return fmt.Errorf("压缩剪贴板：%w", err)
	}
	if err := zw.Flush(); err != nil {
		return fmt.Errorf("压缩剪贴板：%w", err)
	}
	msg := make([]byte, 16, 16+comp.Len())
	msg[0] = 0x1f
	binary.BigEndian.PutUint32(msg[8:], uint32(len(archive)))
	binary.BigEndian.PutUint32(msg[12:], uint32(comp.Len()))
	return s.send(append(msg, comp.Bytes()...))
}

func (s *Session) checkPasteboardAccepted() error {
	info := s.ServerInit()
	if !info.Accepts(0x0b) || !info.Accepts(0x1f) {
		return errors.New("服务端不接受剪贴板消息 0x0b/0x1f")
	}
	return nil
}

// readPasteboard 读取 0x1f（类型字节已读）。超限时读完并丢弃正文，不断开会话。
func (s *Session) readPasteboard(u *Update) error {
	var head [15]byte
	if _, err := io.ReadFull(s.br, head[:]); err != nil {
		return fmt.Errorf("读取剪贴板头：%w", noEOF(err))
	}
	rawSize := int64(binary.BigEndian.Uint32(head[7:11]))
	compSize := int64(binary.BigEndian.Uint32(head[11:15]))
	if compSize > maxPasteboardCompressed || rawSize > maxPasteboardArchive {
		if err := discard(s.br, compSize); err != nil {
			return fmt.Errorf("丢弃过大的剪贴板：%w", err)
		}
		u.PasteboardTooLarge = true
		return nil
	}
	comp := make([]byte, compSize)
	if _, err := io.ReadFull(s.br, comp); err != nil {
		return fmt.Errorf("读取剪贴板正文：%w", noEOF(err))
	}
	empty := ""
	if rawSize == 0 {
		u.Pasteboard = &empty
		return nil
	}
	zr, err := zlib.NewReader(bytes.NewReader(comp))
	if err != nil {
		return fmt.Errorf("初始化剪贴板 zlib：%w", err)
	}
	// 流只做了 sync flush，读满声明的大小即可，不等流结束。
	archive := make([]byte, rawSize)
	if _, err := io.ReadFull(zr, archive); err != nil {
		return fmt.Errorf("解压剪贴板：%w", noEOF(err))
	}
	u.PasteboardArchive = archive
	text, tooLarge, err := parseArchiveText(archive)
	if err != nil {
		return err
	}
	if tooLarge {
		u.PasteboardTooLarge = true
		return nil
	}
	u.Pasteboard = &text
	return nil
}

// archiveReader 从内存里按大端 u32 长度读取归档，每次读取都检查剩余字节。
type archiveReader struct{ b []byte }

func (r *archiveReader) u32() (uint32, error) {
	if len(r.b) < 4 {
		return 0, errors.New("剪贴板归档被截断")
	}
	v := binary.BigEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v, nil
}

func (r *archiveReader) bytes(n uint32) ([]byte, error) {
	if uint64(n) > uint64(len(r.b)) {
		return nil, fmt.Errorf("剪贴板归档长度 %d 超出剩余 %d 字节", n, len(r.b))
	}
	v := r.b[:n:n]
	r.b = r.b[n:]
	return v, nil
}

// count 读取一个计数，并按每项至少 minSize 字节检查它不超过剩余长度。
func (r *archiveReader) count(minSize int) (uint32, error) {
	n, err := r.u32()
	if err != nil {
		return 0, err
	}
	if uint64(n) > uint64(len(r.b)/minSize) {
		return 0, fmt.Errorf("剪贴板归档计数 %d 超出剩余 %d 字节", n, len(r.b))
	}
	return n, nil
}

// PasteboardTag 是剪贴板 flavor 的一组原始键值。
type PasteboardTag struct{ Key, Value []byte }

// PasteboardFlavor 是一个剪贴板 item 中的数据表示。
type PasteboardFlavor struct {
	Name     string
	Reserved uint32
	Tags     []PasteboardTag
	Data     []byte
}

// PasteboardItem 包含一个剪贴板条目的所有 flavor。
type PasteboardItem struct{ Flavors []PasteboardFlavor }

// ParsePasteboardArchive 按 889 格式逐个读取 item，直到归档字节用完。
// 返回的 tag 键值和 flavor 数据引用原始归档。
func ParsePasteboardArchive(archive []byte) ([]PasteboardItem, error) {
	r := archiveReader{b: archive}
	var items []PasteboardItem
	for len(r.b) > 0 {
		count, err := r.count(minFlavorSize)
		if err != nil {
			return nil, err
		}
		var item PasteboardItem
		for range count {
			flavor, err := r.flavor(true)
			if err != nil {
				return nil, err
			}
			item.Flavors = append(item.Flavors, flavor)
		}
		items = append(items, item)
	}
	return items, nil
}

func (r *archiveReader) sizedBytes() ([]byte, error) {
	n, err := r.u32()
	if err != nil {
		return nil, err
	}
	return r.bytes(n)
}

func (r *archiveReader) flavor(keepTags bool) (PasteboardFlavor, error) {
	var flavor PasteboardFlavor
	name, err := r.sizedBytes()
	if err != nil {
		return flavor, err
	}
	flavor.Name = string(name)
	flavor.Reserved, err = r.u32()
	if err != nil {
		return flavor, err
	}
	count, err := r.count(minTagSize)
	if err != nil {
		return flavor, err
	}
	for range count {
		key, err := r.sizedBytes()
		if err != nil {
			return flavor, err
		}
		value, err := r.sizedBytes()
		if err != nil {
			return flavor, err
		}
		if keepTags {
			flavor.Tags = append(flavor.Tags, PasteboardTag{Key: key, Value: value})
		}
	}
	flavor.Data, err = r.sizedBytes()
	return flavor, err
}

// parseArchiveText 按 889 格式读取 item；找到文本后不再解析剩余部分。
// 返回第一个非空 public.utf8-plain-text 的数据；没有则返回空串。
func parseArchiveText(archive []byte) (text string, tooLarge bool, err error) {
	r := &archiveReader{b: archive}
	for len(r.b) > 0 {
		flavors, err := r.count(minFlavorSize)
		if err != nil {
			return "", false, err
		}
		for range flavors {
			flavor, err := r.flavor(false)
			if err != nil {
				return "", false, err
			}
			if flavor.Name == pasteboardTextFlavor && len(flavor.Data) > 0 {
				if len(flavor.Data) > maxPasteboardText {
					return "", true, nil
				}
				return string(flavor.Data), false, nil
			}
		}
	}
	return "", false, nil
}
