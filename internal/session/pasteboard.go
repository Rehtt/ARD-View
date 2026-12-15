package session

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net/url"
	"unicode"
	"unicode/utf8"

	"golang.org/x/image/tiff"
)

// 剪贴板的长度上限。做成变量只是为了让测试能调小，运行时不会修改。
var (
	maxPasteboardCompressed int64 = 16 << 20 // 压缩后大小
	maxPasteboardArchive    int64 = 16 << 20 // 解压后大小
	maxPasteboardText             = 1 << 20  // 文本（UTF-8 字节）
	maxPasteboardPixels     int64 = 64 << 20 // TIFF 转 PNG 的像素上限
)

const (
	pasteboardTextFlavor    = "public.utf8-plain-text"
	pasteboardPNGFlavor     = "public.png"
	pasteboardTIFFFlavor    = "public.tiff"
	pasteboardFileURLFlavor = "public.file-url"
	pngSignature            = "\x89PNG\r\n\x1a\n"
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
	return s.SendPasteboard(PasteboardContent{Text: text})
}

// PasteboardContent 是要放到 Mac 剪贴板上的内容。
// 通常 Text 和 PNG 放在同一个 item 里；Files 非空时每个路径各自生成一个 file URL item，
// 且不能同时设置 Text 或 PNG。
type PasteboardContent struct {
	Text  string   // 空表示没有文本
	PNG   []byte   // 空表示没有图片
	Files []string // 要放到剪贴板上的文件 POSIX 绝对路径；仅用于构建 file URL，不读取本地文件
}

// SendPasteboard 把内容放到 Mac 的剪贴板上；空内容清空它。可从其他 goroutine 调用。
func (s *Session) SendPasteboard(content PasteboardContent) error {
	if err := s.checkPasteboardAccepted(); err != nil {
		return err
	}
	archive, err := buildPasteboardArchive(content)
	if err != nil {
		return err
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

func buildPasteboardArchive(content PasteboardContent) ([]byte, error) {
	if len(content.Files) > 0 {
		return buildPasteboardFileURLsArchive(content)
	}
	if len(content.Text) > maxPasteboardText {
		return nil, fmt.Errorf("剪贴板文本长度 %d 超过上限 %d", len(content.Text), maxPasteboardText)
	}
	if len(content.PNG) > 0 && !bytes.HasPrefix(content.PNG, []byte(pngSignature)) {
		return nil, errors.New("剪贴板图片不是 PNG")
	}

	var count uint32
	archive := binary.BigEndian.AppendUint32(nil, 0)
	if content.Text != "" {
		count++
		archive = appendPasteboardFlavorHeader(archive, pasteboardTextFlavor, nil, len(content.Text))
		archive = append(archive, content.Text...)
	}
	if len(content.PNG) > 0 {
		count++
		archive = appendPasteboardFlavorHeader(archive, pasteboardPNGFlavor, [][2]string{
			{"com.apple.ostype", "PNGf"},
			{"public.mime-type", "image/png"},
			{"com.apple.nspboard-type", "Apple PNG pasteboard type"},
			{"public.filename-extension", "png"},
		}, len(content.PNG))
	}
	if size := int64(len(archive)) + int64(len(content.PNG)); size > maxPasteboardArchive {
		return nil, fmt.Errorf("剪贴板归档长度 %d 超过上限 %d", size, maxPasteboardArchive)
	}
	binary.BigEndian.PutUint32(archive, count)
	return append(archive, content.PNG...), nil
}

func buildPasteboardFileURLsArchive(content PasteboardContent) ([]byte, error) {
	if content.Text != "" || len(content.PNG) > 0 {
		return nil, errors.New("剪贴板 file URL 不能与文本或 PNG 同用")
	}
	var archive []byte
	for _, path := range content.Files {
		if err := validatePasteboardFilePath(path); err != nil {
			return nil, err
		}
		fileURL := (&url.URL{Scheme: "file", Path: path}).String()
		archive = binary.BigEndian.AppendUint32(archive, 1)
		archive = appendPasteboardFlavorHeader(archive, pasteboardFileURLFlavor, nil, len(fileURL))
		archive = append(archive, fileURL...)
	}
	if size := int64(len(archive)); size > maxPasteboardArchive {
		return nil, fmt.Errorf("剪贴板归档长度 %d 超过上限 %d", size, maxPasteboardArchive)
	}
	return archive, nil
}

func validatePasteboardFilePath(path string) error {
	if len(path) == 0 || path[0] != '/' {
		return fmt.Errorf("剪贴板文件路径 %q 必须是非空的 POSIX 绝对路径", path)
	}
	if !utf8.ValidString(path) {
		return fmt.Errorf("剪贴板文件路径 %q 不是合法 UTF-8", path)
	}
	for _, r := range path {
		if unicode.IsControl(r) {
			return fmt.Errorf("剪贴板文件路径 %q 含控制字符", path)
		}
	}
	return nil
}

func appendPasteboardFlavorHeader(archive []byte, name string, tags [][2]string, dataSize int) []byte {
	archive = binary.BigEndian.AppendUint32(archive, uint32(len(name)))
	archive = append(archive, name...)
	archive = binary.BigEndian.AppendUint32(archive, 0) // 保留
	archive = binary.BigEndian.AppendUint32(archive, uint32(len(tags)))
	for _, tag := range tags {
		for _, field := range tag {
			archive = binary.BigEndian.AppendUint32(archive, uint32(len(field)))
			archive = append(archive, field...)
		}
	}
	return binary.BigEndian.AppendUint32(archive, uint32(dataSize))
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
	text, tooLarge, imageData, err := parseArchiveContent(archive, true)
	if err != nil {
		return err
	}
	u.PasteboardPNG = imageData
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
	text, tooLarge, _, err = parseArchiveContent(archive, false)
	return text, tooLarge, err
}

func parseArchiveContent(archive []byte, extractImage bool) (string, bool, []byte, error) {
	var text, pngData, tiffData []byte
	err := scanArchiveFlavors(archive, func(flavor PasteboardFlavor) bool {
		if len(flavor.Data) == 0 {
			return true
		}
		switch flavor.Name {
		case pasteboardTextFlavor:
			if text == nil {
				text = flavor.Data
			}
		case pasteboardPNGFlavor:
			if extractImage && pngData == nil && bytes.HasPrefix(flavor.Data, []byte(pngSignature)) {
				pngData = flavor.Data
			}
		case pasteboardTIFFFlavor:
			if extractImage && tiffData == nil {
				tiffData = flavor.Data
			}
		}
		return text == nil || (extractImage && pngData == nil)
	})
	// 找到文本后，继续寻找图片，但仍容忍归档剩余部分损坏。
	if err != nil && text == nil {
		return "", false, nil, err
	}
	imageData := pasteboardImage(pngData, tiffData)
	if len(text) > maxPasteboardText {
		return "", true, imageData, nil
	}
	return string(text), false, imageData, nil
}

func pasteboardImage(pngData, tiffData []byte) []byte {
	if pngData != nil || tiffData == nil {
		return pngData
	}
	reader := bytes.NewReader(tiffData)
	config, err := tiff.DecodeConfig(reader)
	if err != nil || config.Width <= 0 || config.Height <= 0 || int64(config.Width) > maxPasteboardPixels/int64(config.Height) {
		return nil
	}
	reader.Reset(tiffData)
	img, err := tiff.Decode(reader)
	if err != nil {
		return nil
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil
	}
	return out.Bytes()
}

func scanArchiveFlavors(archive []byte, visit func(PasteboardFlavor) bool) error {
	r := &archiveReader{b: archive}
	for len(r.b) > 0 {
		flavors, err := r.count(minFlavorSize)
		if err != nil {
			return err
		}
		for range flavors {
			flavor, err := r.flavor(false)
			if err != nil {
				return err
			}
			if !visit(flavor) {
				return nil
			}
		}
	}
	return nil
}
