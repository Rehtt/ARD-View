package session

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"io"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/image/tiff"
)

// 0x0b 在位图第 1 字节的 0x10 位，0x1f 在第 3 字节的 0x01 位。
func pasteboardCommands() [16]byte {
	var c [16]byte
	c[1] = 0x10
	c[3] = 0x01
	return c
}

func pbFlavor(name string, tags [][2]string, data string) []byte {
	b := cat(u32(uint32(len(name))), []byte(name), u32(0), u32(uint32(len(tags))))
	for _, tag := range tags {
		b = cat(b, u32(uint32(len(tag[0]))), []byte(tag[0]), u32(uint32(len(tag[1]))), []byte(tag[1]))
	}
	return cat(b, u32(uint32(len(data))), []byte(data))
}

func pbItem(flavors ...[]byte) []byte {
	return cat(u32(uint32(len(flavors))), cat(flavors...))
}

// pbMessage 构造 0x1f 消息：sync flush、不结束的独立 zlib 流。
func pbMessage(archive []byte, rawSize int) []byte {
	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	_, _ = zw.Write(archive)
	_ = zw.Flush()
	return cat([]byte{0x1f, 0, 0, 0}, u32(0), u32(uint32(rawSize)), u32(uint32(comp.Len())), comp.Bytes())
}

func pbOK(archive []byte) []byte { return pbMessage(archive, len(archive)) }

// pbRead 让假 Mac 依次发送 msgs，并返回客户端读到的每条更新（出错时返回错误）。
func pbRead(t *testing.T, msgs ...[]byte) ([]Update, error) {
	t.Helper()
	sess, err := startPairCommands(t, 10, 10, 0, pasteboardCommands(), nil, func(m *fakeMac) {
		m.readN(m.rd, 20+4+44)
		for _, msg := range msgs {
			m.send(msg)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	var out []Update
	for range msgs {
		u, err := sess.ReadUpdate()
		if err != nil {
			return out, err
		}
		out = append(out, u)
	}
	return out, nil
}

func wantText(t *testing.T, u Update, want string) {
	t.Helper()
	if u.Pasteboard == nil || *u.Pasteboard != want || u.PasteboardTooLarge {
		t.Fatalf("Pasteboard = %v（过大 %v），期望 %q", u.Pasteboard, u.PasteboardTooLarge, want)
	}
}

func TestParsePasteboardArchive(t *testing.T) {
	png := pbFlavor("public.png", [][2]string{{"名字", "图像"}, {"\x00k", "\xff"}}, "\x89PNG")
	binary.BigEndian.PutUint32(png[4+len("public.png"):], 0x12345678)
	archive := cat(pbItem(png, pbFlavor("public.tiff", nil, "II")), pbItem(pbFlavor(pasteboardTextFlavor, nil, "你好")))
	want := []PasteboardItem{
		{Flavors: []PasteboardFlavor{
			{Name: "public.png", Reserved: 0x12345678, Tags: []PasteboardTag{
				{Key: []byte("名字"), Value: []byte("图像")}, {Key: []byte("\x00k"), Value: []byte("\xff")},
			}, Data: []byte("\x89PNG")},
			{Name: "public.tiff", Data: []byte("II")},
		}},
		{Flavors: []PasteboardFlavor{{Name: pasteboardTextFlavor, Data: []byte("你好")}}},
	}
	if got, err := ParsePasteboardArchive(archive); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("归档解析结果：%+v，错误：%v", got, err)
	}
	if got, err := ParsePasteboardArchive(nil); err != nil || len(got) != 0 {
		t.Fatalf("空归档解析结果：%+v，错误：%v", got, err)
	}
	if got, err := ParsePasteboardArchive(pbItem()); err != nil || len(got) != 1 || len(got[0].Flavors) != 0 {
		t.Fatalf("空 item 解析结果：%+v，错误：%v", got, err)
	}
	badTag := pbFlavor("public.png", [][2]string{{"k", "v"}}, "data")
	binary.BigEndian.PutUint32(badTag[4+len("public.png")+8+4+len("k"):], 0xffffffff)
	for name, input := range map[string][]byte{
		"截断":         archive[:len(archive)-1],
		"flavor 数越界": u32(0xffffffff),
		"tag 长度越界":   pbItem(badTag),
		"尾部损坏":       cat(archive, []byte{0}),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParsePasteboardArchive(input); err == nil {
				t.Fatal("期望返回错误")
			}
		})
	}
	text, tooLarge, err := parseArchiveText(cat(archive, []byte{0}))
	if text != "你好" || tooLarge || err != nil {
		t.Fatalf("首个文本后的损坏不应影响文本读取：%q，过大 %v，错误 %v", text, tooLarge, err)
	}
}

func TestReadPasteboardArchive(t *testing.T) {
	archive := pbItem(pbFlavor("public.png", nil, "\x89PNG"))
	large := pbItem(pbFlavor(pasteboardTextFlavor, nil, strings.Repeat("a", (1<<20)+1)))
	updates, err := pbRead(t, pbOK(archive), pbMessage(nil, 0), pbOK(large))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(updates[0].PasteboardArchive, archive) {
		t.Fatal("未保留图片归档")
	}
	if updates[1].PasteboardArchive != nil {
		t.Fatal("rawSize 为 0 时归档应为 nil")
	}
	if update := updates[2]; !update.PasteboardTooLarge || update.Pasteboard != nil || !bytes.Equal(update.PasteboardArchive, large) {
		t.Fatalf("文本超限时应保留完整归档：过大 %v，归档长度 %d", update.PasteboardTooLarge, len(update.PasteboardArchive))
	}
}

func TestFetchPasteboardWire(t *testing.T) {
	sess, err := startPairCommands(t, 10, 10, 0, pasteboardCommands(), nil, func(m *fakeMac) {
		m.readN(m.rd, 20+4+44)
		m.expect(m.rd, "fetch", []byte{0x0b, 0, 0, 0, 0, 0, 0, 0})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.FetchPasteboard(); err != nil {
		t.Fatal(err)
	}
}

func TestSendPasteboardTextWire(t *testing.T) {
	const name = "public.utf8-plain-text"
	zh := "你好 äöü € ✓\n第二行"
	for _, tc := range []struct{ name, text, archive string }{
		{"中文", zh, string(cat(u32(1), u32(22), []byte(name), u32(0), u32(0), u32(uint32(len(zh))), []byte(zh)))},
		{"空串", "", "\x00\x00\x00\x00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess, err := startPairCommands(t, 10, 10, 0, pasteboardCommands(), nil, func(m *fakeMac) {
				m.readN(m.rd, 20+4+44)
				head := m.readN(m.rd, 16)
				if head == nil {
					return
				}
				if !bytes.Equal(head[:8], []byte{0x1f, 0, 0, 0, 0, 0, 0, 0}) {
					t.Errorf("头前 8 字节 %x", head[:8])
				}
				rawSize := int(u32v(head[8:12]))
				compSize := int(u32v(head[12:16]))
				if rawSize != len(tc.archive) {
					t.Errorf("解压后大小 %d，期望 %d", rawSize, len(tc.archive))
				}
				comp := m.readN(m.rd, compSize)
				zr, err := zlib.NewReader(bytes.NewReader(comp))
				if err != nil {
					t.Error(err)
					return
				}
				got := make([]byte, rawSize)
				if _, err := io.ReadFull(zr, got); err != nil {
					t.Error(err)
					return
				}
				if string(got) != tc.archive {
					t.Errorf("归档 %x，期望 %x", got, tc.archive)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := sess.SendPasteboardText(tc.text); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func u32v(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func TestSendPasteboardWire(t *testing.T) {
	const pngData = "\x89PNG\r\n\x1a\n图片"
	imageFlavor := pbFlavor("public.png", [][2]string{
		{"com.apple.ostype", "PNGf"},
		{"public.mime-type", "image/png"},
		{"com.apple.nspboard-type", "Apple PNG pasteboard type"},
		{"public.filename-extension", "png"},
	}, pngData)
	for _, tc := range []struct {
		name    string
		content PasteboardContent
		archive []byte
	}{
		{"只有 PNG", PasteboardContent{PNG: []byte(pngData)}, pbItem(imageFlavor)},
		{"文本和 PNG", PasteboardContent{Text: "你好", PNG: []byte(pngData)}, pbItem(pbFlavor("public.utf8-plain-text", nil, "你好"), imageFlavor)},
		{"两个文件", PasteboardContent{Files: []string{"/private/tmp/a.txt", "/private/tmp/b.txt"}}, cat(
			pbItem(pbFlavor("public.file-url", nil, "file:///private/tmp/a.txt")),
			pbItem(pbFlavor("public.file-url", nil, "file:///private/tmp/b.txt")),
		)},
		{"清空", PasteboardContent{}, pbItem()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess, err := startPairCommands(t, 10, 10, 0, pasteboardCommands(), nil, func(m *fakeMac) {
				m.readN(m.rd, 20+4+44)
				m.expect(m.rd, "发送剪贴板", pbOK(tc.archive))
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := sess.SendPasteboard(tc.content); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBuildPasteboardFileURLArchive(t *testing.T) {
	cases := []struct {
		name  string
		files []string
		urls  []string
	}{
		{
			name:  "单文件",
			files: []string{"/private/tmp/ard-clip-a.txt"},
			urls:  []string{"file:///private/tmp/ard-clip-a.txt"},
		},
		{
			name:  "多文件与百分号编码",
			files: []string{"/private/tmp/ard clip/你好 #1.txt", "/private/tmp/b.txt"},
			urls: []string{
				"file:///private/tmp/ard%20clip/%E4%BD%A0%E5%A5%BD%20%231.txt",
				"file:///private/tmp/b.txt",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			archive, err := buildPasteboardArchive(PasteboardContent{Files: tc.files})
			if err != nil {
				t.Fatal(err)
			}
			var wantArchive []byte
			var wantItems []PasteboardItem
			for _, fileURL := range tc.urls {
				wantArchive = append(wantArchive, pbItem(pbFlavor(pasteboardFileURLFlavor, nil, fileURL))...)
				wantItems = append(wantItems, PasteboardItem{Flavors: []PasteboardFlavor{{
					Name: pasteboardFileURLFlavor,
					Data: []byte(fileURL),
				}}})
			}
			if !bytes.Equal(archive, wantArchive) {
				t.Fatalf("归档 = %x，期望 %x", archive, wantArchive)
			}
			items, err := ParsePasteboardArchive(archive)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(items, wantItems) {
				t.Fatalf("解析结果 = %+v，期望 %+v", items, wantItems)
			}
			for _, item := range items {
				if len(item.Flavors) != 1 || len(item.Flavors[0].Tags) != 0 || item.Flavors[0].Reserved != 0 {
					t.Fatalf("file URL item 结构异常：%+v", item)
				}
			}
		})
	}
}

func TestBuildPasteboardFileURLRejectsInvalid(t *testing.T) {
	for _, tc := range []struct {
		name      string
		content   PasteboardContent
		wantError string
	}{
		{"空路径", PasteboardContent{Files: []string{""}}, "绝对路径"},
		{"相对路径", PasteboardContent{Files: []string{"private/tmp/a.txt"}}, "绝对路径"},
		{"含 NUL", PasteboardContent{Files: []string{"/private/tmp/a\x00b"}}, "控制字符"},
		{"含换行", PasteboardContent{Files: []string{"/private/tmp/a\nb"}}, "控制字符"},
		{"非法 UTF-8", PasteboardContent{Files: []string{"/private/tmp/\xff"}}, "UTF-8"},
		{"与文本冲突", PasteboardContent{Text: "x", Files: []string{"/private/tmp/a"}}, "不能与"},
		{"与 PNG 冲突", PasteboardContent{PNG: []byte(pngSignature), Files: []string{"/private/tmp/a"}}, "不能与"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := buildPasteboardArchive(tc.content); err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("错误 = %v，期望包含 %q", err, tc.wantError)
			}
		})
	}
}

func TestBuildPasteboardFileURLArchiveLimit(t *testing.T) {
	content := PasteboardContent{Files: []string{"/private/tmp/ard-clip-a.txt"}}
	archive, err := buildPasteboardArchive(content)
	if err != nil {
		t.Fatal(err)
	}
	oldLimit := maxPasteboardArchive
	t.Cleanup(func() { maxPasteboardArchive = oldLimit })
	maxPasteboardArchive = int64(len(archive) - 1)
	if _, err := buildPasteboardArchive(content); err == nil || !strings.Contains(err.Error(), "归档长度") {
		t.Fatalf("归档超限错误 = %v", err)
	}
	maxPasteboardArchive = int64(len(archive))
	if _, err := buildPasteboardArchive(content); err != nil {
		t.Fatalf("恰好等于上限应通过：%v", err)
	}
}

func TestSendPasteboardRejectsInvalidImage(t *testing.T) {
	sess, err := startPairCommands(t, 10, 10, 0, pasteboardCommands(), nil, func(m *fakeMac) {
		m.readN(m.rd, 20+4+44)
		m.expect(m.rd, "下一条消息", []byte{0x04, 1, 0, 0, 0, 0, 0, 0x41})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.SendPasteboard(PasteboardContent{PNG: []byte("不是 PNG")}); err == nil || !strings.Contains(err.Error(), "不是 PNG") {
		t.Fatalf("非 PNG 错误 = %v", err)
	}
	content := PasteboardContent{Text: "你好", PNG: []byte("\x89PNG\r\n\x1a\n")}
	archive, err := buildPasteboardArchive(content)
	if err != nil {
		t.Fatal(err)
	}
	oldLimit := maxPasteboardArchive
	t.Cleanup(func() { maxPasteboardArchive = oldLimit })
	maxPasteboardArchive = int64(len(archive) - 1)
	if err := sess.SendPasteboard(content); err == nil || !strings.Contains(err.Error(), "归档长度") {
		t.Fatalf("归档超限错误 = %v", err)
	}
	if err := sess.SendKey(0x41, true); err != nil {
		t.Fatal(err)
	}
}

func TestReadPasteboardImage(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	pixel := color.NRGBA{R: 200, G: 75, B: 10, A: 255}
	img.SetNRGBA(1, 1, pixel)
	var pngData, tiffData bytes.Buffer
	if err := png.Encode(&pngData, img); err != nil {
		t.Fatal(err)
	}
	if err := tiff.Encode(&tiffData, img, nil); err != nil {
		t.Fatal(err)
	}
	pngFlavor := pbFlavor("public.png", nil, pngData.String())
	tiffFlavor := pbFlavor("public.tiff", nil, tiffData.String())
	textFlavor := pbFlavor("public.utf8-plain-text", nil, "你好")
	largeText := pbFlavor("public.utf8-plain-text", nil, strings.Repeat("x", (1<<20)+1))
	for _, tc := range []struct {
		name         string
		archive      []byte
		text         string
		textTooLarge bool
		keepsPNG     bool
		convertsTIFF bool
		pixelLimit   int64
	}{
		{name: "只有 PNG", archive: pbItem(pbFlavor("public.png", nil, ""), pngFlavor), keepsPNG: true},
		{name: "只有 TIFF", archive: pbItem(tiffFlavor), convertsTIFF: true},
		{name: "跨 item 优先 PNG", archive: cat(pbItem(tiffFlavor), pbItem(pngFlavor)), keepsPNG: true, pixelLimit: 1},
		{name: "损坏的 TIFF 保留文本", archive: pbItem(pbFlavor("public.tiff", nil, "损坏"), textFlavor), text: "你好"},
		{name: "像素超限", archive: pbItem(tiffFlavor), pixelLimit: 5},
		{name: "文本和 PNG", archive: pbItem(textFlavor, pngFlavor), text: "你好", keepsPNG: true},
		{name: "文本后的归档损坏", archive: cat(pbItem(textFlavor, tiffFlavor), []byte{0}), text: "你好", convertsTIFF: true},
		{name: "文本超限保留图片", archive: pbItem(largeText, pngFlavor), textTooLarge: true, keepsPNG: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.pixelLimit != 0 {
				oldLimit := maxPasteboardPixels
				t.Cleanup(func() { maxPasteboardPixels = oldLimit })
				maxPasteboardPixels = tc.pixelLimit
			}
			updates, err := pbRead(t, pbOK(tc.archive))
			if err != nil {
				t.Fatal(err)
			}
			update := updates[0]
			if tc.textTooLarge {
				if update.Pasteboard != nil || !update.PasteboardTooLarge {
					t.Fatal("期望文本超限且没有文本")
				}
			} else {
				wantText(t, update, tc.text)
			}
			switch {
			case tc.keepsPNG:
				if !bytes.Equal(update.PasteboardPNG, pngData.Bytes()) {
					t.Fatal("PNG 未原样返回")
				}
			case tc.convertsTIFF:
				decoded, err := png.Decode(bytes.NewReader(update.PasteboardPNG))
				if err != nil {
					t.Fatal(err)
				}
				if decoded.Bounds() != img.Bounds() || color.NRGBAModel.Convert(decoded.At(1, 1)) != pixel {
					t.Fatal("TIFF 转 PNG 后尺寸或像素有误")
				}
			default:
				if update.PasteboardPNG != nil {
					t.Fatal("不应提取图片")
				}
			}
		})
	}
}

func TestReadPasteboard(t *testing.T) {
	utf16 := "\x4f\x60\x59\x7d" // 你好，UTF-16BE
	threeFlavors := pbItem(
		pbFlavor("public.utf16-plain-text", nil, utf16),
		pbFlavor("public.utf8-plain-text", [][2]string{{"k1", "v1"}, {"key2", ""}}, "你好 a\x00b\r\n"),
		pbFlavor("com.apple.traditional-mac-plain-text", nil, "xx"),
	)
	twoItems := cat(
		pbItem(pbFlavor("public.png", nil, "\x89PNG"), pbFlavor("public.tiff", nil, "II")),
		pbItem(pbFlavor("public.utf8-plain-text", nil, "第二个")),
	)
	promise := pbItem(pbFlavor("public.utf8-plain-text", nil, ""))
	raw := rawRect(0, 0, 2, 1, pixels(2, 1, 5))
	z := func() []byte {
		var b bytes.Buffer
		zw := zlib.NewWriter(&b)
		_, _ = zw.Write(pixels(2, 1, 9))
		_ = zw.Flush()
		return b.Bytes()
	}()
	ups, err := pbRead(t,
		fbUpdate(1, zlibRect(0, 1, 2, 1, z)),
		pbOK(threeFlavors),
		pbOK(twoItems),
		pbMessage(nil, 0),
		pbOK(promise),
		pbOK(pbItem()),
		fbUpdate(1, raw),
	)
	if err != nil {
		t.Fatal(err)
	}
	wantText(t, ups[1], "你好 a\x00b\r\n")
	wantText(t, ups[2], "第二个")
	wantText(t, ups[3], "")
	wantText(t, ups[4], "")
	wantText(t, ups[5], "")
	if len(ups[0].Rects) != 1 || len(ups[6].Rects) != 1 || ups[6].Pasteboard != nil {
		t.Fatalf("画面更新异常：%+v %+v", ups[0], ups[6])
	}
}

// 压缩后大小、解压后大小、文本都超限时不断开会话，下一条消息正常。
func TestPasteboardTooLarge(t *testing.T) {
	oldC, oldA, oldT := maxPasteboardCompressed, maxPasteboardArchive, maxPasteboardText
	t.Cleanup(func() { maxPasteboardCompressed, maxPasteboardArchive, maxPasteboardText = oldC, oldA, oldT })
	maxPasteboardText = 8
	text := pbOK(pbItem(pbFlavor("public.utf8-plain-text", nil, "123456789")))
	big := pbOK(pbItem(pbFlavor("public.utf8-plain-text", nil, strings.Repeat("a", 4))))
	maxPasteboardCompressed = int64(len(big)) - 16 - 1
	maxPasteboardArchive = 1 << 20
	ok := pbOK(pbItem(pbFlavor("public.utf8-plain-text", nil, "ok")))
	if int64(len(ok))-16 > maxPasteboardCompressed {
		t.Fatalf("测试上限 %d 太小", maxPasteboardCompressed)
	}
	// 压缩后过大
	ups, err := pbRead(t, big, ok)
	if err != nil || !ups[0].PasteboardTooLarge || ups[0].Pasteboard != nil || ups[0].PasteboardArchive != nil {
		t.Fatalf("压缩后过大：%+v %v", ups, err)
	}
	wantText(t, ups[1], "ok")
	// 解压后过大
	maxPasteboardCompressed = 1 << 20
	maxPasteboardArchive = 10
	ups, err = pbRead(t, big, ok)
	if err != nil || !ups[0].PasteboardTooLarge || ups[0].Pasteboard != nil || ups[0].PasteboardArchive != nil {
		t.Fatalf("解压后过大：%+v %v", ups, err)
	}
	// 文本过长
	maxPasteboardArchive = 1 << 20
	ups, err = pbRead(t, text, ok)
	if err != nil || !ups[0].PasteboardTooLarge || ups[0].Pasteboard != nil {
		t.Fatalf("文本过长：%+v %v", ups, err)
	}
	wantText(t, ups[1], "ok")
}

func TestPasteboardCorrupt(t *testing.T) {
	good := pbItem(pbFlavor("public.utf8-plain-text", nil, "abc"))
	badName := cat(u32(1), u32(0xfffffff0), []byte("x"))
	badTags := cat(u32(1), u32(1), []byte("n"), u32(0), u32(0xffffffff))
	badItems := cat(u32(0xffffffff))
	short := pbMessage(good, len(good)+10)
	garbage := cat([]byte{0x1f, 0, 0, 0}, u32(0), u32(20), u32(5), []byte{1, 2, 3, 4, 5})
	flipped2 := pbOK(good)
	flipped2[16+3] ^= 0xff
	for name, msg := range map[string][]byte{
		"名字长度越界":     pbOK(badName),
		"tag 数巨大":    pbOK(badTags),
		"flavor 数巨大": pbOK(badItems),
		"归档截断":       pbOK(good[:len(good)-1]),
		"zlib 损坏":    garbage,
		"zlib 流中损坏":  flipped2,
		"字节不足":       short,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := pbRead(t, msg); err == nil {
				t.Fatal("期望返回错误")
			}
		})
	}
}

func TestPasteboardSendLimitAndAccepts(t *testing.T) {
	sess, err := startPairCommands(t, 10, 10, 0, pasteboardCommands(), nil, func(m *fakeMac) {
		m.readN(m.rd, 20+4+44)
		m.expect(m.rd, "下一条消息", []byte{0x04, 1, 0, 0, 0, 0, 0, 0x41})
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.SendPasteboardText(strings.Repeat("a", maxPasteboardText+1)); err == nil {
		t.Fatal("超长文本应返回错误")
	}
	if err := sess.SendKey(0x41, true); err != nil {
		t.Fatal(err)
	}
	for name, commands := range map[string][16]byte{
		"只有 0x0b": {1: 0x10},
		"只有 0x1f": {3: 0x01},
		"都没有":     {},
	} {
		t.Run(name, func(t *testing.T) {
			sess, err := startPairCommands(t, 10, 10, 0, commands, nil, func(m *fakeMac) {
				m.readN(m.rd, 20+4+44)
				m.expect(m.rd, "第一条消息", []byte{0x04, 1, 0, 0, 0, 0, 0, 0x41})
			})
			if err != nil {
				t.Fatal(err)
			}
			if sess.FetchPasteboard() == nil || sess.SendPasteboardText("x") == nil {
				t.Fatal("期望两个方法都返回错误")
			}
			if err := sess.SendKey(0x41, true); err != nil {
				t.Fatal(err)
			}
		})
	}
}
