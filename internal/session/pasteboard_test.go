package session

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"io"
	"reflect"
	"strings"
	"testing"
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
