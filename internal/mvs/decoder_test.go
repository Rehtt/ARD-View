package mvs

import (
	"encoding/binary"
	"errors"
	"math/rand"
	"testing"
)

// writer 是高位优先的位写入器，末尾补零。
type writer struct {
	bytes  []byte
	window uint64
	held   uint32
}

func (w *writer) put(value uint32, bits uint32) *writer {
	w.window = w.window<<bits | uint64(value)&((1<<bits)-1)
	w.held += bits
	for w.held >= 8 {
		w.held -= 8
		w.bytes = append(w.bytes, byte(w.window>>w.held))
	}
	return w
}

func (w *writer) bits(text string) *writer {
	for _, c := range text {
		if c == ' ' || c == '\t' || c == '\n' {
			continue
		}
		var v uint32
		if c == '1' {
			v = 1
		}
		w.put(v, 1)
	}
	return w
}

func (w *writer) done() []byte {
	if w.held > 0 {
		w.put(0, 8-w.held)
	}
	b := w.bytes
	w.bytes = nil
	return b
}

// tablesBody 是全 1 的量化表，系数就是它自己反量化后的值。
func tablesBody() []byte {
	body := []byte{kindTables}
	for range 128 {
		body = append(body, 1)
	}
	return body
}

// fullBody 把命令流和数据流各加上结束标记，按 Mac 起始的粗精度（3、5）组成完整更新。
func fullBody(commands, data *writer) []byte {
	commands.put(mark, 8)
	data.put(mark, 8)
	c, d := commands.done(), data.done()
	offset := 6 + len(c)
	body := []byte{kindFull, 3, 5, byte(offset >> 16), byte(offset >> 8), byte(offset)}
	body = append(body, c...)
	return append(body, d...)
}

func newTestDecoder(t testing.TB, w, h int) *Decoder {
	t.Helper()
	d := NewDecoder()
	d.Resize(w, h)
	drew, err := d.Decode(0, 0, 0, 0, tablesBody())
	if drew || err != nil {
		t.Fatalf("tables: %v %v", drew, err)
	}
	return d
}

func (d *Decoder) pixel(i int) uint32 { return binary.LittleEndian.Uint32(d.pixels[i*4:]) }

func (d *Decoder) setPixel(i int, v uint32) { binary.LittleEndian.PutUint32(d.pixels[i*4:], v) }

func tileAt(d *Decoder, x, y int) []uint32 {
	out := make([]uint32, 64)
	for i := range out {
		out[i] = d.pixel((y+i/8)*d.Width() + x + i%8)
	}
	return out
}

func rgb(r, g, b uint8) uint32 {
	return opaque | uint32(b)<<16 | uint32(g)<<8 | uint32(r)
}

func all(px []uint32, want uint32) bool {
	for _, p := range px {
		if p != want {
			return false
		}
	}
	return true
}

// one 是一条命令，在流起始的那一位之后，覆盖一个瓦片。
func one(command uint32) *writer {
	c := &writer{}
	c.bits("0").put(command, 3).bits("0")
	return c
}

func mustDecode(t *testing.T, d *Decoder, x, y, w, h int, body []byte) {
	t.Helper()
	if _, err := d.Decode(x, y, w, h, body); err != nil {
		t.Fatal(err)
	}
}

func TestWhiteTileFillsTheTileAndNothingElse(t *testing.T) {
	d := newTestDecoder(t, 16, 8)
	body := fullBody(one(0), &writer{})
	if drew, err := d.Decode(0, 0, 8, 8, body); !drew || err != nil {
		t.Fatal(drew, err)
	}
	if !all(tileAt(d, 0, 0), white) {
		t.Error("tile 0 not white")
	}
	if !all(tileAt(d, 8, 0), black) {
		t.Error("tile 1 not black")
	}
}

func TestRepeatCoversTilesInRowsAndClipsEdges(t *testing.T) {
	d := newTestDecoder(t, 24, 16)
	// "1" 加四位 3：五个瓦片，即矩形六个瓦片少一个，再由一个单瓦片命令补完。
	commands := &writer{}
	commands.bits("0").put(0, 3).bits("1 0011").put(0, 3).bits("0")
	body := fullBody(commands, &writer{})
	mustDecode(t, d, 0, 0, 20, 12, body)
	for y := range 16 {
		for x := range 24 {
			want := black
			if x < 20 && y < 12 {
				want = white
			}
			if got := d.pixel(y*24 + x); got != want {
				t.Fatalf("%d,%d: %x want %x", x, y, got, want)
			}
		}
	}
}

func TestRepeatOverSixteenIsCountedInSevenBitGroups(t *testing.T) {
	w := &writer{}
	w.bits("0 1 0011 1 1111").put(3, 8).bits("1 1111").put(0x80|5, 8).put(2, 8)
	bytes := w.done()
	r := newBits(bytes, 0)
	for i, want := range []uint32{1, 5, 3 + 17, (2<<7 | 5) + 17} {
		if got := tilesCovered(&r); got != want {
			t.Errorf("#%d: %d want %d", i, got, want)
		}
	}
}

func TestBlackAndWhiteTileIsRowMaskThenPixels(t *testing.T) {
	d := newTestDecoder(t, 8, 8)
	data := &writer{}
	// 除第一行外每行都是白的；第一行是它的像素掩码。
	data.put(0b0111_1111, 8).put(0b1000_0001, 8)
	mustDecode(t, d, 0, 0, 8, 8, fullBody(one(3), data))
	px := tileAt(d, 0, 0)
	want := []uint32{white, black, black, black, black, black, black, white}
	for i, v := range want {
		if px[i] != v {
			t.Errorf("px[%d]=%x want %x", i, px[i], v)
		}
	}
	if !all(px[8:], white) {
		t.Error("rows 1.. not white")
	}
}

func TestColouredTileOneOrTwoColoursAndReuse(t *testing.T) {
	d := newTestDecoder(t, 32, 8)
	commands := &writer{}
	// 同一命令覆盖四个瓦片："1" 和 2，即比 2 多 2。
	commands.bits("0").put(4, 3).bits("1 0010")
	data := &writer{}
	// 单色：Y 76，Cb、Cr 居中，灰。
	data.bits("0 0").put(76, 8).put(32, 6).put(32, 6)
	// 双色，红和蓝：每行都是掩码，置位处为第一种颜色。
	data.bits("1 0").put(76, 8).put(21, 6).put(63, 6).put(29, 8).put(63, 6).put(26, 6)
	data.put(0, 8)
	for range 8 {
		data.put(0b1111_0000, 8)
	}
	// 再用上次的单色，不读颜色；再用上次的双色。
	data.bits("0 1").bits("1 1").put(0xff, 8)
	mustDecode(t, d, 0, 0, 32, 8, fullBody(commands, data))
	grey := ycc(76, 128, 128)
	if grey != rgb(76, 76, 76) {
		t.Fatalf("grey %x", grey)
	}
	if !all(tileAt(d, 0, 0), grey) {
		t.Error("tile 0")
	}
	red, blue := ycc(76, 84, 252), ycc(29, 252, 104)
	two := tileAt(d, 8, 0)
	for i, v := range []uint32{red, red, red, red, blue, blue, blue, blue} {
		if two[i] != v {
			t.Errorf("two[%d]=%x want %x", i, two[i], v)
		}
	}
	if !all(tileAt(d, 16, 0), grey) {
		t.Error("tile 2")
	}
	if !all(tileAt(d, 24, 0), red) {
		t.Error("a row whose bit is set is the first colour")
	}
}

func TestCopiesTakeTileBeforeAndTileAbove(t *testing.T) {
	d := newTestDecoder(t, 16, 16)
	commands := &writer{}
	// 白，向右复制它；然后从上方复制，以及黑。
	commands.bits("0").put(0, 3).bits("0").put(1, 3).bits("0").put(2, 3).bits("0").put(3, 3).bits("0")
	data := &writer{}
	data.put(0, 8)
	for range 8 {
		data.put(0, 8)
	}
	mustDecode(t, d, 0, 0, 16, 16, fullBody(commands, data))
	if !all(tileAt(d, 8, 0), white) {
		t.Error("tile (8,0)")
	}
	if !all(tileAt(d, 0, 8), white) {
		t.Error("tile (0,8)")
	}
	if !all(tileAt(d, 8, 8), black) {
		t.Error("tile (8,8)")
	}
}

// flatTile：Y 的 DC 为 -8，其余为零，经参考变换是平坦的 127 灰。
func flatTile(data *writer) {
	// 不是复制，色度已发送，第一种精度；两个色度 DC 都是 0。
	data.bits("0 0 0").bits("00 00")
	// Y 的 DC，0 减 8：三个 1 和一个 0，三位 0，正。
	data.bits("1110 000 0")
	// 块结束。
	data.bits("0 01 0")
}

func TestDCTTileIsInvertedByReferenceTransform(t *testing.T) {
	d := newTestDecoder(t, 8, 8)
	data := &writer{}
	flatTile(data)
	mustDecode(t, d, 0, 0, 8, 8, fullBody(one(5), data))
	if px := tileAt(d, 0, 0); !all(px, rgb(127, 127, 127)) {
		t.Errorf("%x", px)
	}
}

func refinementBody(tail bool) []byte {
	r := &writer{}
	r.bits("01").put(0, 6).bits("0 1010").bits("0 1010")
	if tail {
		r.put(0x6d, 8).put(0x76, 8).put(0x73, 8)
	}
	return append([]byte{kindPartial, 14, 19}, r.done()...)
}

func TestRefinedTileIsCachedAndDrawnAgainByIndex(t *testing.T) {
	d := newTestDecoder(t, 16, 8)
	commands := &writer{}
	commands.bits("0").put(5, 3).bits("0").put(0, 3).bits("0")
	data := &writer{}
	flatTile(data)
	mustDecode(t, d, 0, 0, 16, 8, fullBody(commands, data))

	// 细化：Y 一个系数（DC）；两个色度 DC 仍为 0，AC 系数是块结束。
	if drew, err := d.Decode(0, 0, 8, 8, refinementBody(true)); !drew || err != nil {
		t.Fatal(drew, err)
	}
	if !all(tileAt(d, 0, 0), rgb(127, 127, 127)) {
		t.Error("refined tile")
	}
	if !all(tileAt(d, 8, 0), white) {
		t.Error("tile 1")
	}
	// 还没画过缓存时，"下一个"是第一个：刚细化的那个。
	later := one(7)
	if drew, err := d.Decode(8, 0, 8, 8, fullBody(later, &writer{})); !drew || err != nil {
		t.Fatal(drew, err)
	}
	if !all(tileAt(d, 8, 0), rgb(127, 127, 127)) {
		t.Error("cached tile")
	}
}

func TestTileNotCodedByFullUpdateCannotBeRefined(t *testing.T) {
	d := newTestDecoder(t, 8, 8)
	mustDecode(t, d, 0, 0, 8, 8, fullBody(one(0), &writer{}))
	if _, err := d.Decode(0, 0, 8, 8, refinementBody(false)); err != ErrUnrefinable {
		t.Fatalf("got %v", err)
	}
}

func TestPartialCopyRepeatsFullUpdatesCopy(t *testing.T) {
	d := newTestDecoder(t, 16, 8)
	commands := &writer{}
	commands.bits("0").put(0, 3).bits("0").put(1, 3).bits("0")
	mustDecode(t, d, 0, 0, 16, 8, fullBody(commands, &writer{}))
	// 在复制的瓦片上盖点别的，再让部分更新重复那次复制。
	d.setPixel(8, black)
	d.setPixel(0, rgb(1, 2, 3))
	r := &writer{}
	r.bits("00 10")
	r.put(0x6d, 8).put(0x76, 8).put(0x73, 8)
	body := append([]byte{kindPartial, 14, 19}, r.done()...)
	mustDecode(t, d, 0, 0, 16, 8, body)
	if got := d.pixel(8); got != rgb(1, 2, 3) {
		t.Errorf("got %x: copied again from where the copy came from", got)
	}
}

func TestRefusesWhatDoesNotFitOrEndOnItsMark(t *testing.T) {
	d := NewDecoder()
	d.Resize(8, 8)
	body := fullBody(one(0), &writer{})
	if _, err := d.Decode(0, 0, 8, 8, body); err != ErrNoTables {
		t.Fatalf("got %v", err)
	}
	mustDecode(t, d, 0, 0, 0, 0, tablesBody())
	var be BoundsError
	if _, err := d.Decode(0, 0, 16, 8, body); !errors.As(err, &be) {
		t.Fatalf("got %v", err)
	}
	cut := append([]byte(nil), body...)
	cut[len(cut)-1] = 0
	if _, err := d.Decode(0, 0, 8, 8, cut); err != (MarkError{Want: mark, Got: 0}) {
		t.Fatalf("got %v", err)
	}
	if _, err := d.Decode(0, 0, 0, 0, []byte{kindTables, 1}); err != TablesError(2) {
		t.Fatalf("got %v", err)
	}
	if _, err := d.Decode(0, 0, 8, 8, []byte{7}); err != KindError(7) {
		t.Fatalf("got %v", err)
	}
}

func TestReferenceTransformMatchesKnownOutputs(t *testing.T) {
	ones := [64]int32{}
	for i := range ones {
		ones[i] = 1
	}
	// 只有 DC 就是均值，加上变换的舍入。
	var coef [64]int16
	coef[0] = 80
	for i, s := range idct(&coef, &ones) {
		if s != 138 {
			t.Fatalf("[%d]=%d", i, s)
		}
	}
	// 一个水平频率：关于中心对称，并在中心两侧反相。
	coef = [64]int16{}
	coef[1] = 100
	samples := idct(&coef, &ones)
	for r := range 8 {
		row := samples[r*8 : r*8+8]
		for i := range row {
			if row[i] != samples[i] {
				t.Fatalf("row %d differs", r)
			}
		}
		for x := range 4 {
			if int(row[x])-128 != 128-int(row[7-x]) {
				t.Errorf("not odd about the centre at %d", x)
			}
		}
		if row[0] <= row[3] || row[3] <= 128 {
			t.Errorf("row %v", row)
		}
	}
}

func TestMalformedInputIsRefused(t *testing.T) {
	d := newTestDecoder(t, 8, 8)
	cases := []struct {
		name string
		x, y int
		w, h int
		body []byte
	}{
		{"空正文", 0, 0, 8, 8, nil},
		{"完整更新太短", 0, 0, 8, 8, []byte{kindFull, 0, 0}},
		{"部分更新太短", 0, 0, 8, 8, []byte{kindPartial, 0}},
		{"数据流偏移越过正文", 0, 0, 8, 8, []byte{kindFull, 3, 5, 0xff, 0xff, 0xff, 0}},
		{"x 越界", 8, 0, 8, 8, fullBody(one(0), &writer{})},
		{"y 越界", 0, 8, 8, 8, fullBody(one(0), &writer{})},
		{"宽越界", 1, 0, 8, 8, fullBody(one(0), &writer{})},
		{"负坐标", -1, 0, 8, 8, fullBody(one(0), &writer{})},
		{"量化表 128 字节", 0, 0, 0, 0, tablesBody()[:128]},
		{"量化表 130 字节", 0, 0, 0, 0, append(tablesBody(), 0)},
	}
	for _, c := range cases {
		if drew, err := d.Decode(c.x, c.y, c.w, c.h, c.body); err == nil || drew {
			t.Errorf("%s: drew=%v err=%v", c.name, drew, err)
		}
	}
	// 没有量化表就来完整更新和部分更新。
	n := NewDecoder()
	n.Resize(8, 8)
	for _, body := range [][]byte{fullBody(one(0), &writer{}), {kindPartial, 0, 0, 0}} {
		if _, err := n.Decode(0, 0, 8, 8, body); err != ErrNoTables {
			t.Errorf("got %v", err)
		}
	}
	// 没有 Resize 的解码器，任何矩形都越界。
	if _, err := NewDecoder().Decode(0, 0, 8, 8, []byte{kindFull, 0, 0, 0, 0, 6}); err == nil {
		t.Error("expected error")
	}
}

func TestResizeKeepsTablesAndCache(t *testing.T) {
	d := newTestDecoder(t, 8, 8)
	data := &writer{}
	flatTile(data)
	mustDecode(t, d, 0, 0, 8, 8, fullBody(one(5), data))
	mustDecode(t, d, 0, 0, 8, 8, refinementBody(true))
	d.Resize(8, 8)
	if !all(tileAt(d, 0, 0), black) {
		t.Error("not black after resize")
	}
	mustDecode(t, d, 0, 0, 8, 8, fullBody(one(7), &writer{}))
	if !all(tileAt(d, 0, 0), rgb(127, 127, 127)) {
		t.Error("cache lost")
	}
	img := d.Image()
	if img.Rect.Dx() != 8 || img.Pix[3] != 255 || img.Pix[0] != 127 {
		t.Errorf("image %v %v", img.Rect, img.Pix[:4])
	}
}

func decodeNoPanic(t testing.TB, d *Decoder, x, y, w, h int, body []byte) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panic %v: x=%d y=%d w=%d h=%d body=%x", r, x, y, w, h, body)
		}
	}()
	_, _ = d.Decode(x, y, w, h, body)
}

func TestRandomBodiesDoNotPanic(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	d := newTestDecoder(t, 40, 24)
	for i := range 6000 {
		body := make([]byte, rng.Intn(300))
		rng.Read(body)
		if len(body) > 0 {
			switch i % 4 {
			case 0:
				body[0] = kindFull
			case 1:
				body[0] = kindPartial
			case 2:
				body[0] = byte(rng.Intn(4))
			}
		}
		// 让完整更新的数据流偏移落在正文内，多走到几条命令路径。
		if len(body) >= 6 && body[0] == kindFull {
			off := 6 + rng.Intn(len(body)-5)
			body[3], body[4], body[5] = byte(off>>16), byte(off>>8), byte(off)
		}
		w, h := rng.Intn(48), rng.Intn(32)
		x, y := rng.Intn(48), rng.Intn(32)
		if i%3 == 0 {
			x, y, w, h = 0, 0, 40, 24
		}
		decodeNoPanic(t, d, x, y, w, h, body)
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(byte(0), []byte{kindFull, 3, 5, 0, 0, 7, 0x00, 0x6d, 0x6d})
	f.Add(byte(1), []byte{kindPartial, 14, 19, 0, 0x6d, 0x76, 0x73})
	f.Add(byte(2), tablesBody())
	f.Fuzz(func(t *testing.T, sel byte, body []byte) {
		d := NewDecoder()
		d.Resize(24, 16)
		_, _ = d.Decode(0, 0, 0, 0, tablesBody())
		x, y, w, h := 0, 0, 24, 16
		if sel&1 != 0 {
			x, y, w, h = int(sel>>1)&15, int(sel>>5)&7, 9, 7
		}
		decodeNoPanic(t, d, x, y, w, h, body)
	})
}

func benchBody(w, h int, command uint32) []byte {
	tiles := (w + 7) / 8 * ((h + 7) / 8)
	commands := &writer{}
	commands.bits("0")
	data := &writer{}
	for left := tiles; left > 0; {
		n := min(left, 1<<20)
		commands.put(command, 3)
		// 重复计数：n 个瓦片，n-17 用三字节扩展。
		switch {
		case n == 1:
			commands.bits("0")
		case n < 17:
			commands.bits("1").put(uint32(n-2), 4)
		default:
			v := uint32(n - 17)
			commands.bits("1 1111").put(v&0x7f|0x80, 8).put(v>>7&0x7f|0x80, 8).put(v>>14&0x7f, 8)
		}
		left -= n
	}
	if command == 5 {
		for range tiles {
			flatTile(data)
		}
	}
	return fullBody(commands, data)
}

func BenchmarkDecode(b *testing.B) {
	for _, c := range []struct {
		name    string
		command uint32
	}{{"4K白", 0}, {"4KDCT", 5}} {
		b.Run(c.name, func(b *testing.B) {
			d := newTestDecoder(b, 3840, 2160)
			body := benchBody(3840, 2160, c.command)
			b.SetBytes(3840 * 2160 * 4)
			b.ResetTimer()
			for range b.N {
				if _, err := d.Decode(0, 0, 3840, 2160, body); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
