// Package mvs 解码 Apple 屏幕共享的 Adaptive 画面（编码号 0x3f3）。
//
// 本文件移植自 zDesk（https://github.com/andrewtheguy/zdesk）的
// frontend/wasm/apple-adaptive/src/decoder.rs，提交 cc4ef5ea21d260957164be9f0ce83790fd3b357e，
// MIT 许可，见同目录 LICENSE-zdesk。
//
// Mac 只发送它认识的第一种编码：8×8 瓦片的 Adaptive 画面。每个矩形都画在解码器
// 自己的帧缓冲上：复制已有的瓦片、按索引取缓存瓦片、或在上一次完整更新留下的
// 系数上做细化。解码逻辑与 Apple 自己的查看器一致，包括对异常码流的处理，
// 因为 Mac 是按"查看器会怎样处理上一个更新"来编码下一个更新的。
//
// 一个矩形的正文（u32 长度之后的字节）有三种：
//   - 完整更新（0）：两种精度，一条命令流和一条数据流；
//   - 部分更新（1）：一条流，细化上次完整更新留下的瓦片；
//   - 量化表（2）：必须先于第一幅画面。
//
// 系数是 JPEG 的：zigzag 顺序，参考库的整数逆变换和 YCbCr，每块全分辨率。
// 本包只依赖标准库。
package mvs

import (
	"encoding/binary"
	"image"
)

// Encoding 是 Adaptive 画面的编码号。
const Encoding = 0x3f3

const (
	kindFull    = 0
	kindPartial = 1
	kindTables  = 2
	// tablesLen 是量化表消息的长度：类型字节，64 个亮度项，64 个色度项。
	tablesLen = 129
	// overread 是码流可以读过正文末尾多远：流会比实际消耗的多预读几个字节，
	// 且更新的最后一个瓦片可以刚好结束在最后一个字节。
	overread = 500
	// mark 是完整更新两条流的结束标记，也是部分更新三个标记的第一个。
	mark = 0x6d
)

// partialMarks：部分更新以 "mvs" 结尾。
var partialMarks = [3]uint32{0x6d, 0x76, 0x73}

// 缓存索引从 1 开始，写到 64999 后回到 1，读取最大到 65000。
const (
	cacheReadMax  = 65000
	cacheWriteMax = 64999
	// 一个缓存瓦片：64 个亮度系数、15 个 Cr、20 个 Cb，zigzag 顺序。
	cachedY    = 64
	cachedCr   = 15
	cachedCb   = 20
	cachedSize = cachedY + cachedCr + cachedCb
)

// 像素以 uint32 运算，小端落到内存即 R、G、B、A。
const (
	opaque uint32 = 0xff00_0000
	white  uint32 = 0xffff_ffff
	black         = opaque
)

// 复用颜色的双色瓦片在尚未读过任何颜色时画的初始值（查看器自己的起始值）。
const (
	firstPairA uint32 = 0xffff_ffff
	firstPairB uint32 = 0xffb5_d5fe
)

// natural 是 JPEG zigzag 顺序中第 k 个系数的自然位置，末尾多 16 项，
// 供越过末尾的游程读取。
var natural = [80]int{
	0, 1, 8, 16, 9, 2, 3, 10, 17, 24, 32, 25, 18, 11, 4, 5, 12, 19, 26, 33, 40, 48, 41, 34, 27, 20,
	13, 6, 7, 14, 21, 28, 35, 42, 49, 56, 57, 50, 43, 36, 29, 22, 15, 23, 30, 37, 44, 51, 58, 59,
	52, 45, 38, 31, 39, 46, 53, 60, 61, 54, 47, 55, 62, 63, 63, 63, 63, 63, 63, 63, 63, 63, 63, 63,
	63, 63, 63, 63, 63, 63,
}

// bits 按高位优先读码流。越过末尾读到 0，past 说明越过多远。
type bits struct {
	data   []byte
	next   int // 下一个要放进 window 的字节
	window uint64
	held   uint32
}

func newBits(data []byte, at int) bits {
	return bits{data: data, next: at}
}

// get 读下一个 n 位，n 最大 24。
func (b *bits) get(n uint32) uint32 {
	for b.held < n {
		var by byte
		if b.next < len(b.data) {
			by = b.data[b.next]
		}
		b.next++
		b.window = (b.window<<8 | uint64(by)) & 0xffff_ffff_ffff
		b.held += 8
	}
	b.held -= n
	return uint32((b.window >> b.held) & ((1 << n) - 1))
}

func (b *bits) bit() bool { return b.get(1) == 1 }

// past 报告码流是否已读过正文末尾 overread 字节以外。
func (b *bits) past() bool { return b.next > len(b.data)+overread }

// tilesCovered 读重复计数，即一条命令覆盖几个瓦片：
// 0 位是 1 个；1 加 4 位（小于 15）是该值加 2；1、1111 后接最多 3 字节
// （每字节低 7 位，低位在前），是该数加 17。
func tilesCovered(b *bits) uint32 {
	if !b.bit() {
		return 1
	}
	short := b.get(4)
	if short != 15 {
		return short + 2
	}
	first := b.get(8)
	if first&0x80 == 0 {
		return first + 17
	}
	second := b.get(8)
	if second&0x80 == 0 {
		return (second<<7 | (first & 0x7f)) + 17
	}
	third := b.get(8)
	return (third<<14 | (second&0x7f)<<7 | (first & 0x7f)) + 17
}

// signedNumber 读有符号数：k 个 1 和一个 0，然后 k=0 时读一位（置位则为 1，后跟符号）；
// k=1、2 时是 2 或 4 加 1 或 2 位；更大时是 8(k−2) 加 3 位，每种后跟符号位，置位为负。
func signedNumber(b *bits) (int16, error) {
	var ones uint32
	for b.bit() {
		ones++
		if ones == 39 {
			return 0, ErrCoefficients
		}
	}
	var magnitude uint32
	var negative bool
	switch ones {
	case 0:
		if !b.bit() {
			return 0, nil
		}
		magnitude = 1
		negative = b.bit()
	case 1:
		magnitude = 2 + b.get(1)
		negative = b.bit()
	case 2:
		magnitude = 4 + b.get(2)
		negative = b.bit()
	default:
		magnitude = 8*(ones-2) + b.get(3)
		negative = b.bit()
	}
	m := int16(magnitude)
	if negative {
		return -m, nil // int16 取负自动回绕，与 wrapping_neg 一致
	}
	return m, nil
}

// huffman 是 JPEG 标准亮度 AC 哈夫曼表，细化时的色度用它编码。
type huffman struct {
	max    [17]int32 // 每个长度的最大码，没有则为 -1
	offset [17]int32 // 每个长度的首个值减去其首个码
}

var acLuminanceBits = [16]uint8{0, 2, 1, 3, 3, 2, 4, 3, 5, 5, 4, 4, 0, 0, 1, 0x7d}

var acLuminanceValues = [162]uint8{
	0x01, 0x02, 0x03, 0x00, 0x04, 0x11, 0x05, 0x12, 0x21, 0x31, 0x41, 0x06, 0x13, 0x51, 0x61, 0x07,
	0x22, 0x71, 0x14, 0x32, 0x81, 0x91, 0xa1, 0x08, 0x23, 0x42, 0xb1, 0xc1, 0x15, 0x52, 0xd1, 0xf0,
	0x24, 0x33, 0x62, 0x72, 0x82, 0x09, 0x0a, 0x16, 0x17, 0x18, 0x19, 0x1a, 0x25, 0x26, 0x27, 0x28,
	0x29, 0x2a, 0x34, 0x35, 0x36, 0x37, 0x38, 0x39, 0x3a, 0x43, 0x44, 0x45, 0x46, 0x47, 0x48, 0x49,
	0x4a, 0x53, 0x54, 0x55, 0x56, 0x57, 0x58, 0x59, 0x5a, 0x63, 0x64, 0x65, 0x66, 0x67, 0x68, 0x69,
	0x6a, 0x73, 0x74, 0x75, 0x76, 0x77, 0x78, 0x79, 0x7a, 0x83, 0x84, 0x85, 0x86, 0x87, 0x88, 0x89,
	0x8a, 0x92, 0x93, 0x94, 0x95, 0x96, 0x97, 0x98, 0x99, 0x9a, 0xa2, 0xa3, 0xa4, 0xa5, 0xa6, 0xa7,
	0xa8, 0xa9, 0xaa, 0xb2, 0xb3, 0xb4, 0xb5, 0xb6, 0xb7, 0xb8, 0xb9, 0xba, 0xc2, 0xc3, 0xc4, 0xc5,
	0xc6, 0xc7, 0xc8, 0xc9, 0xca, 0xd2, 0xd3, 0xd4, 0xd5, 0xd6, 0xd7, 0xd8, 0xd9, 0xda, 0xe1, 0xe2,
	0xe3, 0xe4, 0xe5, 0xe6, 0xe7, 0xe8, 0xe9, 0xea, 0xf1, 0xf2, 0xf3, 0xf4, 0xf5, 0xf6, 0xf7, 0xf8,
	0xf9, 0xfa,
}

func newHuffmanACLuminance() huffman {
	var h huffman
	for i := range h.max {
		h.max[i] = -1
	}
	var code, first int32
	for i, c := range acLuminanceBits {
		length := i + 1
		count := int32(c)
		if count > 0 {
			h.offset[length] = first - code
			code += count
			h.max[length] = code - 1
			first += count
		}
		code <<= 1
	}
	return h
}

// decode 读下一个符号；遇到任何长度都没有的码时读一位并返回 0（块结束），
// 与查看器的读法一致。
func (h *huffman) decode(b *bits) uint8 {
	var code int32
	for length := 1; length <= 16; length++ {
		code = code<<1 | int32(b.get(1))
		if code <= h.max[length] {
			return acLuminanceValues[code+h.offset[length]]
		}
	}
	b.get(1)
	return 0
}

// block 是一个瓦片的三个块，均为自然顺序。
type block struct {
	y, cb, cr [64]int16
}

// coded 是完整更新用系数编码某瓦片后留下的内容，供部分更新细化。
type coded struct {
	precision uint8
	y         [64]int8 // zigzag 顺序，DC 在前，每个一个有符号字节
	cr, cb    int8
	hasCr     bool // 对应 Rust 的 Option<i8>
	hasCb     bool
}

// tileRec 是查看器为帧缓冲每个瓦片保存的记录。
type tileRec struct {
	coded coded
	// update 是最后画过该瓦片的完整更新序号。
	update uint32
	// 若该更新是复制的：被复制的瓦片序号，以及复制时取自帧缓冲的像素位置。
	hasCopied  bool
	copiedFrom int
	copiedAt   int
}

// tables 是消息 2 的量化表，自然顺序。
type tables struct {
	luminance   [64]int32
	chrominance [64]int32
}

// Decoder 是一路 Mac Adaptive 画面的解码状态：帧缓冲、各瓦片上次的编码，
// 以及跨矩形保留的状态。零值不可用，请用 NewDecoder。
type Decoder struct {
	width, height int
	// pixels 逐行，每像素内存顺序 R、G、B、A（与 image.RGBA.Pix 相同）。
	pixels      []byte
	tilesAcross int
	tiles       []tileRec
	tables      *tables
	huffman     huffman
	// updates 是已读完整更新的计数。
	updates uint32
	// cache 按索引存缓存瓦片，首次写入时分配。
	cache   [][cachedSize]int8
	cached  uint32
	written uint16
	// drawn 是上次从缓存画出的索引，"下一个"从它往后数。
	drawn uint16
}

// NewDecoder 返回尚无帧缓冲的解码器，需先 Resize。
func NewDecoder() *Decoder {
	return &Decoder{huffman: newHuffmanACLuminance()}
}

// Resize 换成新尺寸的全黑帧缓冲，没有瓦片被编码过；量化表和缓存保留（与 Mac 一致）。
func (d *Decoder) Resize(width, height int) {
	d.width = width
	d.height = height
	d.pixels = make([]byte, width*height*4)
	for i := 0; i < len(d.pixels); i += 4 {
		binary.LittleEndian.PutUint32(d.pixels[i:], black)
	}
	d.tilesAcross = (width + 7) / 8
	d.tiles = make([]tileRec, d.tilesAcross*((height+7)/8))
}

// Width 返回帧缓冲宽度。
func (d *Decoder) Width() int { return d.width }

// Height 返回帧缓冲高度。
func (d *Decoder) Height() int { return d.height }

// Pixels 返回帧缓冲，逐行，每像素内存顺序 R、G、B、A，Alpha 恒为 255。
// 返回的是内部切片，随后的 Decode/Resize 会改写它。
func (d *Decoder) Pixels() []byte { return d.pixels }

// Image 把帧缓冲包成 *image.RGBA，与解码器共享内存，不复制。
func (d *Decoder) Image() *image.RGBA {
	return &image.RGBA{
		Pix:    d.pixels,
		Stride: d.width * 4,
		Rect:   image.Rect(0, 0, d.width, d.height),
	}
}

func (d *Decoder) px(i int) uint32 {
	return binary.LittleEndian.Uint32(d.pixels[i*4:])
}

// Decode 把一个矩形的正文（u32 长度之后的字节）解码到帧缓冲上，
// 返回是否画了东西（量化表不画）。出错时帧缓冲保留矩形在失败前画下的内容，
// drew 为 false。
func (d *Decoder) Decode(x, y, w, h int, body []byte) (drew bool, err error) {
	if len(body) == 0 {
		return false, ShortError{Kind: 0, Len: 0}
	}
	switch kind := body[0]; kind {
	case kindTables:
		return false, d.setTables(body)
	case kindFull, kindPartial:
		r, err := d.rect(x, y, w, h)
		if err != nil {
			return false, err
		}
		if kind == kindFull {
			err = d.full(r, body)
		} else {
			err = d.partial(r, body)
		}
		return err == nil, err
	default:
		return false, KindError(kind)
	}
}

func (d *Decoder) setTables(body []byte) error {
	if len(body) != tablesLen {
		return TablesError(len(body))
	}
	t := &tables{}
	for i := range 64 {
		t.luminance[i] = int32(body[1+i])
		t.chrominance[i] = int32(body[65+i])
	}
	d.tables = t
	return nil
}

type rect struct{ x, y, w, h int }

func (d *Decoder) boundsError(x, y, w, h int) error {
	return BoundsError{X: x, Y: y, W: w, H: h, Width: d.width, Height: d.height}
}

func (d *Decoder) rect(x, y, w, h int) (rect, error) {
	// 矩形坐标在协议里是 u16，范围外一律按越界处理。
	for _, v := range [4]int{x, y, w, h} {
		if v < 0 || v > 0xffff {
			return rect{}, d.boundsError(x, y, w, h)
		}
	}
	fits := x < d.width && x+w <= d.width && y < d.height && y+h <= d.height
	if !fits {
		return rect{}, d.boundsError(x, y, w, h)
	}
	return rect{x, y, w, h}, nil
}

func (d *Decoder) full(r rect, body []byte) error {
	if len(body) < 6 {
		return ShortError{Kind: kindFull, Len: len(body)}
	}
	if d.tables == nil {
		return ErrNoTables
	}
	tbl := d.tables
	precisions := [2]uint8{body[1], body[2]}
	offset := int(body[3])<<16 | int(body[4])<<8 | int(body[5])
	if offset > len(body) {
		return OffsetError{Offset: offset, Len: len(body)}
	}
	commands := newBits(body, 6)
	data := newBits(body, offset)
	commands.get(1)
	d.updates++

	sc := newScan(r, d.tilesAcross)
	single := black
	pairA, pairB := firstPairA, firstPairB
	var previous block
	lastCoded := -1
	// 前一个瓦片的位置，"复制前一个瓦片"复制的就是它；更新的第一个瓦片是它自己。
	before := sc.at(d.width)
	var drawn [64]uint32
	for {
		if commands.past() {
			return ErrOverrun
		}
		command := commands.get(3)
		covered := tilesCovered(&commands)
		for range covered {
			index := sc.index
			here := sc.at(d.width)
			if index >= len(d.tiles) {
				return d.boundsError(r.x, r.y, r.w, r.h)
			}
			t := &d.tiles[index]
			t.update = d.updates
			t.hasCopied = false
			d.readTile(&sc, &drawn)
			switch command {
			case 0:
				for i := range drawn {
					drawn[i] = white
				}
			case 1:
				if index >= 1 {
					t.hasCopied, t.copiedFrom, t.copiedAt = true, index-1, before
				}
				d.copyInto(&drawn, before)
			case 2:
				above := here - 8*d.width
				if index >= d.tilesAcross {
					t.hasCopied, t.copiedFrom, t.copiedAt = true, index-d.tilesAcross, max(above, 0)
				}
				d.copyInto(&drawn, above)
			case 3:
				masked(&data, &drawn, white, black)
			case 4:
				two := data.bit()
				reuse := data.bit()
				if two {
					if !reuse {
						pairA = colour(&data)
						pairB = colour(&data)
					}
					masked(&data, &drawn, pairA, pairB)
				} else {
					if !reuse {
						single = colour(&data)
					}
					for i := range drawn {
						drawn[i] = single
					}
				}
			case 5:
				var blk block
				var last *tileRec
				if lastCoded >= 0 {
					last = &d.tiles[lastCoded]
				}
				saved, c, err := expandBlock(&data, &previous, precisions, last, &blk)
				if err != nil {
					return err
				}
				switch saved {
				case savedCoded:
					t.coded = c
				case savedLast:
					d.tiles[index] = *last
				}
				previous = blk
				lastCoded = index
				inverse(&blk, tbl, &drawn)
			case 6:
				entry := uint16(data.get(16))
				d.drawCached(entry, tbl, &drawn)
			default:
				d.drawCached(d.drawn+1, tbl, &drawn)
			}
			d.writeTile(&sc, &drawn)
			before = here
			if sc.advance() {
				got := commands.get(8)
				if got != mark {
					return MarkError{Want: mark, Got: got}
				}
				got = data.get(8)
				if got != mark {
					return MarkError{Want: mark, Got: got}
				}
				return nil
			}
		}
		if data.past() {
			return ErrOverrun
		}
	}
}

func (d *Decoder) partial(r rect, body []byte) error {
	if len(body) < 3 {
		return ShortError{Kind: kindPartial, Len: len(body)}
	}
	if d.tables == nil {
		return ErrNoTables
	}
	tbl := d.tables
	crCount := min(body[1], 64)
	cbCount := min(body[2], 64)
	b := newBits(body, 3)
	sc := newScan(r, d.tilesAcross)
	var drawn [64]uint32
	for {
		index := sc.index
		if index >= len(d.tiles) {
			return d.boundsError(r.x, r.y, r.w, r.h)
		}
		t := d.tiles[index]
		switch b.get(2) {
		case 0:
		case 1:
			d.readTile(&sc, &drawn)
			entry, err := d.refine(&b, &t.coded, crCount, cbCount)
			if err != nil {
				return err
			}
			var blk block
			entry.block(&blk)
			inverse(&blk, tbl, &drawn)
			d.cacheEntry(entry)
			d.writeTile(&sc, &drawn)
		case 2:
			// 重复完整更新做过的复制，前提是被复制的瓦片仍是那次更新的。
			if t.hasCopied && t.copiedFrom < len(d.tiles) && d.tiles[t.copiedFrom].update == t.update {
				d.readTile(&sc, &drawn)
				d.copyInto(&drawn, t.copiedAt)
				d.writeTile(&sc, &drawn)
			}
		default:
			var entry uint16
			if b.bit() {
				entry = d.drawn + 1
			} else {
				entry = uint16(b.get(16))
			}
			d.readTile(&sc, &drawn)
			d.drawCached(entry, tbl, &drawn)
			d.writeTile(&sc, &drawn)
		}
		if sc.advance() {
			for _, want := range partialMarks {
				got := b.get(8)
				if got != want {
					return MarkError{Want: want, Got: got}
				}
			}
			return nil
		}
		if b.past() {
			return ErrOverrun
		}
	}
}

// readTile 把 sc 处的瓦片按帧缓冲现状读入 t，矩形边缘以外的像素为黑。
func (d *Decoder) readTile(sc *scan, t *[64]uint32) {
	for i := range t {
		t[i] = black
	}
	w, h := sc.clipped()
	for row := range h {
		start := (sc.y()+row)*d.width + sc.x()
		for c := range w {
			t[row*8+c] = d.px(start + c)
		}
	}
}

// writeTile 把 t 写回帧缓冲，只写矩形覆盖到的部分。
func (d *Decoder) writeTile(sc *scan, t *[64]uint32) {
	w, h := sc.clipped()
	for row := range h {
		start := (sc.y()+row)*d.width + sc.x()
		for c := range w {
			binary.LittleEndian.PutUint32(d.pixels[(start+c)*4:], t[row*8+c])
		}
	}
}

// copyInto 从 at（把帧缓冲看作一整串像素的位置）起取 8 行各 8 个像素到 t。
// 起点在帧缓冲之前的行保持原样，超过末尾的像素也保持原样。
// 注意位置是线性的，行尾会接到下一行，与原实现一致。
func (d *Decoder) copyInto(t *[64]uint32, at int) {
	n := d.width * d.height
	for row := range 8 {
		start := at + row*d.width
		if start < 0 {
			continue
		}
		for c := range 8 {
			if i := start + c; i < n {
				t[row*8+c] = d.px(i)
			}
		}
	}
}

// drawCached 画缓存里 entry 处的瓦片（若有），并把它记为"下一个"的起点。
func (d *Decoder) drawCached(entry uint16, tbl *tables, t *[64]uint32) {
	if entry == 0 || entry > cacheReadMax || uint32(entry) > d.cached {
		return
	}
	if int(entry) >= len(d.cache) {
		return
	}
	cached := &d.cache[entry]
	var blk block
	for k := range cachedY {
		blk.y[natural[k]] = int16(cached[k])
	}
	for k := range cachedCr {
		blk.cr[natural[k]] = int16(cached[cachedY+k])
	}
	for k := range cachedCb {
		blk.cb[natural[k]] = int16(cached[cachedY+cachedCr+k])
	}
	inverse(&blk, tbl, t)
	d.drawn = entry
}

func (d *Decoder) cacheEntry(e *refined) {
	if len(d.cache) == 0 {
		d.cache = make([][cachedSize]int8, cacheReadMax+1)
	}
	d.cached++
	if d.written == cacheWriteMax {
		d.written = 1
	} else {
		d.written++
	}
	slot := &d.cache[d.written]
	copy(slot[:cachedY], e.y[:])
	copy(slot[cachedY:cachedY+cachedCr], e.cr[:])
	copy(slot[cachedY+cachedCr:], e.cb[:])
}

// scan 按行、从左到右、从上到下遍历矩形覆盖的瓦片。
type scan struct {
	rect rect
	// dx、dy 是瓦片在矩形内的位置。
	dx, dy int
	// index 是瓦片在帧缓冲瓦片数组里的序号，row 是其所在行的起始序号。
	index, row, across int
}

func newScan(r rect, across int) scan {
	index := (r.y>>3)*across + (r.x >> 3)
	return scan{rect: r, index: index, row: index, across: across}
}

func (s *scan) x() int { return s.rect.x + s.dx }
func (s *scan) y() int { return s.rect.y + s.dy }

// at 是瓦片左上像素在宽 width 的帧缓冲里的位置。
func (s *scan) at(width int) int { return s.y()*width + s.x() }

// clipped 是矩形覆盖该瓦片的宽高。
func (s *scan) clipped() (int, int) {
	return min(s.rect.w-s.dx, 8), min(s.rect.h-s.dy, 8)
}

// advance 前进到下一个瓦片，返回刚完成的是否最后一个。
func (s *scan) advance() bool {
	s.dx += 8
	if s.dx < s.rect.w {
		s.index++
		return false
	}
	s.dy += 8
	if s.dy >= s.rect.h {
		return true
	}
	s.dx = 0
	s.row += s.across
	s.index = s.row
	return false
}

// masked 先读行掩码，再对掩码位为 0 的每行读像素掩码：置位取 set，否则取 clear；
// 行掩码位为 1 的整行都是 set。
func masked(data *bits, t *[64]uint32, set, clear uint32) {
	rows := data.get(8)
	for row := range 8 {
		if rows&(0x80>>row) != 0 {
			for c := range 8 {
				t[row*8+c] = set
			}
			continue
		}
		pixels := data.get(8)
		for c := range 8 {
			if pixels&(0x80>>c) != 0 {
				t[row*8+c] = set
			} else {
				t[row*8+c] = clear
			}
		}
	}
}

// colour 读一个颜色：8 位 Y，然后 Cb、Cr 各取高 6 位。
func colour(data *bits) uint32 {
	y := uint8(data.get(8))
	cb := uint8(data.get(6) << 2)
	cr := uint8(data.get(6) << 2)
	return ycc(y, cb, cr)
}

// ycc 是 JPEG 的 YCbCr 转 RGB，用参考库的定点系数。
func ycc(y, cb, cr uint8) uint32 {
	const oneHalf = 1 << 15
	cbv := int32(cb) - 128
	crv := int32(cr) - 128
	yv := int32(y)
	r := yv + ((91_881*crv + oneHalf) >> 16)
	g := yv + ((-46_802*crv + -22_554*cbv + oneHalf) >> 16)
	b := yv + ((116_130*cbv + oneHalf) >> 16)
	return opaque | clamp255(b)<<16 | clamp255(g)<<8 | clamp255(r)
}

func clamp255(v int32) uint32 {
	return uint32(min(max(v, 0), 255))
}

// 一个 DCT 瓦片留给它自己记录的东西。
const (
	savedNothing = iota
	savedCoded   // 新的系数记录
	savedLast    // 沿用上一个 DCT 瓦片的整条记录（复制了它的瓦片）
)

// expandBlock 读完整更新的一个 DCT 瓦片：复制位，色度和精度位，需要时的色度 DC，
// Y 的 DC，再到 Y 的 AC 系数。last 是前一个 DCT 瓦片的记录，没有则为 nil。
func expandBlock(data *bits, previous *block, precisions [2]uint8, last *tileRec, blk *block) (int, coded, error) {
	var none coded
	if data.bit() {
		if last == nil {
			return savedNothing, none, nil
		}
		blk.y = previous.y
		blk.cb[0] = previous.cb[0]
		blk.cr[0] = previous.cr[0]
		return savedLast, none, nil
	}
	keep := data.bit()
	precision := precisions[0]
	if data.bit() {
		precision = precisions[1]
	}
	if keep {
		blk.cb[0] = previous.cb[0]
		blk.cr[0] = previous.cr[0]
	} else {
		// 前一个 DC 的一半（向零取整）减去读到的数，再乘 2。
		n, err := signedNumber(data)
		if err != nil {
			return 0, none, err
		}
		blk.cb[0] = (previous.cb[0]/2 - n) * 2
		n, err = signedNumber(data)
		if err != nil {
			return 0, none, err
		}
		blk.cr[0] = (previous.cr[0]/2 - n) * 2
	}
	n, err := signedNumber(data)
	if err != nil {
		return 0, none, err
	}
	blk.y[0] = previous.y[0] - n

	fine := precision >= 15
	k := 1
	saved := true
block:
	for k < 64 {
		early := k < 6
		below := uint8(k) < precision
		// 系数发送时省去低位，单位是 1 左移该位数。
		var shift uint
		switch {
		case !fine && below:
			shift = 3
		case !fine:
			shift = 4
		case below:
			shift = 1
		default:
			shift = 3
		}
		if data.bit() {
			var ones uint32
			for data.bit() {
				ones++
				if early && ones == 33 {
					return 0, none, ErrCoefficients
				}
				if !early && ones == 19 {
					// 查看器保留已有的内容，且不动瓦片记录。
					saved = false
					break block
				}
			}
			var magnitude int32
			if early {
				if ones < 4 {
					magnitude = 2 + 4*int32(ones) + int32(data.get(2))
				} else {
					magnitude = 18 + 8*(int32(ones)-4) + int32(data.get(3))
				}
			} else {
				switch ones {
				case 0:
					magnitude = 2 + int32(data.get(1))
				case 1:
					magnitude = 4 + int32(data.get(2))
				default:
					magnitude = 8*(int32(ones)-1) + int32(data.get(3))
				}
			}
			value := magnitude
			if data.bit() {
				value = -magnitude
			}
			blk.y[natural[k]] = int16(value << shift)
			k++
			continue
		}
		unit := int16(1) << shift
		switch data.get(2) {
		case 0b00:
			k++
		case 0b10:
			blk.y[natural[k]] = unit
			k++
		case 0b11:
			blk.y[natural[k]] = -unit
			k++
		default:
			if !data.bit() {
				break block
			}
			r := data.get(2)
			run := r + 3
			if r == 3 {
				for {
					more := data.get(3)
					run += more
					if more != 7 || k+int(run&0xff) >= 64 {
						break
					}
				}
				if k+int(run&0xff) > 63 {
					return 0, none, ErrCoefficients
				}
				k += int(run & 0xff)
			} else {
				k += int(run)
			}
		}
	}
	if !saved {
		return savedNothing, none, nil
	}
	c := coded{precision: precision, hasCr: true, hasCb: true}
	for i := range c.y {
		c.y[i] = int8(blk.y[natural[i]])
	}
	c.cr = int8(blk.cr[0])
	c.cb = int8(blk.cb[0])
	return savedCoded, c, nil
}

// refined 是细化后的瓦片，zigzag 顺序，即缓存保存的形式。
type refined struct {
	y  [cachedY]int8
	cr [cachedCr]int8
	cb [cachedCb]int8
	// 两个色度块的完整内容，缓存只保留其开头。
	crBlock, cbBlock [64]int16
}

func (r *refined) block(blk *block) {
	for k, c := range r.y {
		blk.y[natural[k]] = int16(c)
	}
	blk.cr = r.crBlock
	blk.cb = r.cbBlock
}

// further 把系数再往远离零的方向推 n 位。
func further(b *bits, coefficient int8, n uint32) int8 {
	more := int8(b.get(n))
	if coefficient < 0 {
		more = -more
	}
	return coefficient + more
}

// refine 读部分更新的代码 1：完整更新留在 Y 系数里的低位，以及按 JPEG 方式编码的色度。
func (d *Decoder) refine(b *bits, c *coded, crCount, cbCount uint8) (*refined, error) {
	precision := int(c.precision)
	count := int(b.get(6)) + 1
	out := &refined{}
	var y [64]int8
	y[0] = c.y[0]

	below := min(count, precision)
	for k := 1; k < below; k++ {
		coefficient := c.y[k]
		switch {
		case precision < 15:
			if coefficient == 0 {
				n, err := signedNumber(b)
				if err != nil {
					return nil, err
				}
				y[k] = int8(n)
			} else {
				y[k] = further(b, coefficient, 3)
			}
		case coefficient == 0:
			// 精细瓦片在精度以下的零已足够接近：一位，置位则再读符号，得 1 或 −1。
			if !b.bit() {
				y[k] = 0
			} else if b.bit() {
				y[k] = -1
			} else {
				y[k] = 1
			}
		default:
			y[k] = further(b, coefficient, 1)
		}
	}
	for k := max(precision, 1); k < count; k++ {
		coefficient := c.y[k]
		if coefficient == 0 {
			n, err := signedNumber(b)
			if err != nil {
				return nil, err
			}
			y[k] = int8(n)
		} else if precision < 15 {
			y[k] = further(b, coefficient, 4)
		} else {
			y[k] = further(b, coefficient, 3)
		}
	}

	chroma := func(dc int8, has bool, count uint8) ([64]int16, error) {
		var blk [64]int16
		if !has {
			return blk, ErrUnrefinable
		}
		bit := b.bit()
		if dc == 0 {
			switch {
			case !bit:
				blk[0] = 0
			case !b.bit():
				blk[0] = 1
			default:
				blk[0] = -1
			}
		} else {
			var step int8
			if bit {
				step = 1
			}
			if dc < 0 {
				step = -step
			}
			blk[0] = int16(dc + step)
		}
		k := 0
		for k < int(count) {
			symbol := d.huffman.decode(b)
			run, size := int(symbol>>4), uint32(symbol&15)
			if size == 0 {
				if run != 15 {
					break
				}
				k += 15
			} else {
				k += run
				value := int32(b.get(size))
				if value < 1<<(size-1) {
					value += 1 - (1 << size)
				}
				blk[natural[k+1]] = int16(value)
			}
			k++
		}
		return blk, nil
	}
	var err error
	if out.crBlock, err = chroma(c.cr, c.hasCr, crCount); err != nil {
		return nil, err
	}
	if out.cbBlock, err = chroma(c.cb, c.hasCb, cbCount); err != nil {
		return nil, err
	}
	out.y = y
	for k := range cachedCr {
		out.cr[k] = int8(out.crBlock[natural[k]])
	}
	for k := range cachedCb {
		out.cb[k] = int8(out.cbBlock[natural[k]])
	}
	return out, nil
}

// inverse 把三个块反量化、逆变换并转成像素。
func inverse(blk *block, tbl *tables, t *[64]uint32) {
	y := idct(&blk.y, &tbl.luminance)
	cb := idct(&blk.cb, &tbl.chrominance)
	cr := idct(&blk.cr, &tbl.chrominance)
	for i := range t {
		t[i] = ycc(y[i], cb[i], cr[i])
	}
}

// JPEG 参考库 jidctint.c 的定点常量。
const (
	constBits = 13
	pass1Bits = 2

	fix0_298631336 = 2446
	fix0_390180644 = 3196
	fix0_541196100 = 4433
	fix0_765366865 = 6270
	fix0_899976223 = 7373
	fix1_175875602 = 9633
	fix1_501321110 = 12299
	fix1_847759065 = 15137
	fix1_961570560 = 16069
	fix2_053119869 = 16819
	fix2_562915447 = 20995
	fix3_072711026 = 25172
)

func descale(x int64, n uint) int64 {
	return (x + (1 << (n - 1))) >> n
}

// butterfly 是一行或一列的偶、奇两半，返回八个未去标度的输出。
func butterfly(v *[8]int64) [8]int64 {
	z2, z3 := v[2], v[6]
	z1 := (z2 + z3) * fix0_541196100
	tmp2 := z1 + z3*-fix1_847759065
	tmp3 := z1 + z2*fix0_765366865
	tmp0 := (v[0] + v[4]) << constBits
	tmp1 := (v[0] - v[4]) << constBits
	tmp10, tmp13, tmp11, tmp12 := tmp0+tmp3, tmp0-tmp3, tmp1+tmp2, tmp1-tmp2

	t0, t1, t2, t3 := v[7], v[5], v[3], v[1]
	z1 = t0 + t3
	z2 = t1 + t2
	z3 = t0 + t2
	z4 := t1 + t3
	z5 := (z3 + z4) * fix1_175875602
	t0 *= fix0_298631336
	t1 *= fix2_053119869
	t2 *= fix3_072711026
	t3 *= fix1_501321110
	z1 *= -fix0_899976223
	z2 *= -fix2_562915447
	z3 = z3*-fix1_961570560 + z5
	z4 = z4*-fix0_390180644 + z5
	t0 += z1 + z3
	t1 += z2 + z4
	t2 += z2 + z3
	t3 += z1 + z4
	return [8]int64{
		tmp10 + t3,
		tmp11 + t2,
		tmp12 + t1,
		tmp13 + t0,
		tmp13 - t0,
		tmp12 - t1,
		tmp11 - t2,
		tmp10 - t3,
	}
}

// limit 把越过 0–255 的样本按参考库的表（经十位掩码读取）折回。
func limit(x int64) uint8 {
	switch i := uint32(int32(x) & 1023); {
	case i < 128:
		return uint8(i + 128)
	case i < 512:
		return 255
	case i < 896:
		return 0
	default:
		return uint8(i - 896)
	}
}

// idct 是 JPEG 参考库的整数逆 DCT（jidctint.c），带输出范围限制。
func idct(coefficients *[64]int16, quantization *[64]int32) [64]uint8 {
	var workspace [64]int32
	for column := range 8 {
		allZero := true
		for row := 1; row < 8; row++ {
			if coefficients[row*8+column] != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			dc := int32((int64(coefficients[column]) * int64(quantization[column])) << pass1Bits)
			for row := range 8 {
				workspace[row*8+column] = dc
			}
			continue
		}
		var v [8]int64
		for row := range 8 {
			v[row] = int64(coefficients[row*8+column]) * int64(quantization[row*8+column])
		}
		out := butterfly(&v)
		for row, value := range out {
			workspace[row*8+column] = int32(descale(value, constBits-pass1Bits))
		}
	}
	var samples [64]uint8
	for row := range 8 {
		line := workspace[row*8 : row*8+8]
		out := samples[row*8 : row*8+8]
		allZero := true
		for _, v := range line[1:] {
			if v != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			s := limit(descale(int64(line[0]), pass1Bits+3))
			for i := range out {
				out[i] = s
			}
			continue
		}
		var v [8]int64
		for i := range v {
			v[i] = int64(line[i])
		}
		values := butterfly(&v)
		for i, value := range values {
			out[i] = limit(descale(value, constBits+pass1Bits+3))
		}
	}
	return samples
}
