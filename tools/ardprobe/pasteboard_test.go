package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rehtt/ard-view/internal/session"
)

func TestPrintPasteboardUpdate(t *testing.T) {
	longValue := strings.Repeat("a", 63) + "图后"
	data := "0123456789abcdef尾"
	archive := binary.BigEndian.AppendUint32(nil, 1)
	appendField := func(value string) {
		archive = binary.BigEndian.AppendUint32(archive, uint32(len(value)))
		archive = append(archive, value...)
	}
	appendField("public.png")
	archive = binary.BigEndian.AppendUint32(archive, 42)
	archive = binary.BigEndian.AppendUint32(archive, 2)
	appendField("名字")
	appendField(longValue)
	appendField("\x00\xff")
	appendField("\n")
	appendField(data)
	archive = binary.BigEndian.AppendUint32(archive, 0)

	var out bytes.Buffer
	dir := t.TempDir()
	update := session.Update{PasteboardArchive: archive, PasteboardTooLarge: true}
	if err := printPasteboardUpdate(&out, 3, update, dir); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("剪贴板 #3：归档 %d 字节，2 个 item\n", len(archive)) +
		"  item1：1 个 flavor\n" +
		"    \"public.png\"：reserved=42，2 个 tag，数据 19 字节，前 16 字节 hex=30313233343536373839616263646566\n" +
		"      tag 名字 = " + strings.Repeat("a", 63) + "…（共 69 字节，已截断）\n" +
		"      tag hex:00ff = hex:0a\n" +
		"  item2：0 个 flavor\n"
	if out.String() != want {
		t.Fatalf("输出 = %q，期望 %q", out.String(), want)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "3-item1-public.png.bin")); err != nil || string(got) != data {
		t.Fatalf("导出数据 = %q，错误 %v", got, err)
	}
	out.Reset()
	empty := ""
	if err := printPasteboardUpdate(&out, 4, session.Update{Pasteboard: &empty}, ""); err != nil {
		t.Fatal(err)
	}
	if err := printPasteboardUpdate(&out, 5, session.Update{PasteboardTooLarge: true}, ""); err != nil {
		t.Fatal(err)
	}
	if want := "剪贴板 #4：剪贴板为空\n剪贴板 #5：剪贴板超过上限，已丢弃\n"; out.String() != want {
		t.Fatalf("输出 = %q，期望 %q", out.String(), want)
	}
}

func TestPasteboardDumpFilename(t *testing.T) {
	if got, want := pasteboardDumpStem(3, 2, "../A-z_0.图:x\\"), "3-item2-.._A-z_0.__x_"; got != want {
		t.Fatalf("文件名 = %q，期望 %q", got, want)
	}
	dir := t.TempDir()
	for _, flavor := range []session.PasteboardFlavor{
		{Name: "a/b", Data: []byte("first")}, {Name: "a:b", Data: []byte("second")},
	} {
		if err := dumpPasteboardFlavor(dir, 1, 1, flavor); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]string{"1-item1-a_b.bin": "first", "1-item1-a_b-2.bin": "second"} {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
			t.Fatalf("%s = %q，期望 %q，错误 %v", name, got, want, err)
		}
	}
}

func TestCheckPasteboardFlags(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		wait                       time.Duration
		dump, send, user, snapshot string
		fileURL                    bool
		hp, adaptive, click        bool
		wantError                  string
	}{
		{name: "未启用"},
		{name: "只监听", wait: time.Second, user: "me"},
		{name: "监听并导出", wait: time.Second, user: "me", dump: "build/pasteboard"},
		{name: "监听并发送", wait: time.Second, user: "me", send: "image.png"},
		{name: "监听并发送 file URL", wait: time.Second, user: "me", fileURL: true},
		{name: "负数", wait: -time.Second, wantError: "不能为负数"},
		{name: "缺少监听时长", dump: "build/pasteboard", wantError: "-pasteboard-dump 必须同时指定"},
		{name: "发送缺少监听时长", send: "image.png", wantError: "-pasteboard-send 必须同时指定"},
		{name: "file URL 缺少监听时长", fileURL: true, wantError: "-pasteboard-send-fileurl 必须同时指定"},
		{name: "缺少用户名", wait: time.Second, wantError: "需要 -user"},
		{name: "file URL 缺少用户名", wait: time.Second, fileURL: true, wantError: "需要 -user"},
		{name: "file URL 与发送 PNG 互斥", wait: time.Second, user: "me", send: "image.png", fileURL: true, wantError: "-pasteboard-send-fileurl 与 -pasteboard-send 不能同用"},
		{name: "截图冲突", wait: time.Second, user: "me", snapshot: "out.png", wantError: "不能与"},
		{name: "file URL 截图冲突", wait: time.Second, user: "me", fileURL: true, snapshot: "out.png", wantError: "不能与"},
		{name: "高性能冲突", wait: time.Second, user: "me", hp: true, wantError: "不能与"},
		{name: "Adaptive 冲突", wait: time.Second, user: "me", adaptive: true, wantError: "不能与"},
		{name: "点击冲突", wait: time.Second, user: "me", click: true, wantError: "不能与"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkPasteboardFlags(tc.wait, tc.dump, tc.send, tc.fileURL, tc.user, tc.snapshot, tc.hp, tc.adaptive, tc.click)
			if tc.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("错误 = %v，期望包含 %q", err, tc.wantError)
			}
		})
	}
}

func smallPasteboardPNG(t *testing.T) []byte {
	t.Helper()
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewNRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestSendPasteboardPNG(t *testing.T) {
	pngData := smallPasteboardPNG(t)
	for _, tc := range []struct {
		name      string
		data      []byte
		wantError string
	}{
		{name: "PNG", data: pngData},
		{name: "非 PNG", data: []byte("非 PNG"), wantError: "不是有效的 PNG"},
		{name: "空文件", data: []byte{}, wantError: "不是有效的 PNG"},
		{name: "文件不存在", wantError: "读取剪贴板图片"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "input.png")
			if tc.data != nil {
				if err := os.WriteFile(filename, tc.data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			var out bytes.Buffer
			sent := false
			err := sendPasteboardPNG(filename, func(content session.PasteboardContent) error {
				sent = true
				if content.Text != "" || !bytes.Equal(content.PNG, tc.data) {
					t.Fatal("文件内容未原样传给发送接口")
				}
				return nil
			}, &out)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || sent || out.Len() != 0 {
					t.Fatalf("错误 = %v，已发送 = %v，输出 = %q", err, sent, out.String())
				}
				return
			}
			want := fmt.Sprintf("已发送 PNG %d 字节到 Mac 剪贴板，请在 Mac 上粘贴验证\n", len(tc.data))
			if err != nil || !sent || out.String() != want {
				t.Fatalf("错误 = %v，已发送 = %v，输出 = %q", err, sent, out.String())
			}
		})
	}
}

func TestSendPasteboardFileURLs(t *testing.T) {
	wantFiles := []string{pasteboardProbeFileA}
	if len(wantFiles) != 1 || wantFiles[0] != "/private/tmp/ard-clip-a.txt" {
		t.Fatalf("固定探测文件路径被改动：%v", wantFiles)
	}
	var out bytes.Buffer
	sent := false
	err := sendPasteboardFileURLs(func(content session.PasteboardContent) error {
		sent = true
		if content.Text != "" || len(content.PNG) != 0 || len(content.Files) != len(wantFiles) {
			t.Fatalf("发送内容异常：%+v", content)
		}
		for i, want := range wantFiles {
			if content.Files[i] != want {
				t.Fatalf("Files[%d] = %q，期望 %q", i, content.Files[i], want)
			}
		}
		return nil
	}, &out)
	if err != nil || !sent {
		t.Fatalf("错误 = %v，已发送 = %v", err, sent)
	}
	for _, want := range []string{
		"已把单个 file URL 写入 Mac 剪贴板",
		"/private/tmp/ard-clip-a.txt",
		"osascript -e 'clipboard info'",
		"Cmd+V",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("输出 %q 缺少 %q", out.String(), want)
		}
	}
	if strings.Contains(out.String(), "ard-clip-b.txt") {
		t.Fatalf("输出 %q 不应包含旧路径", out.String())
	}
	out.Reset()
	sendErr := errors.New("发送失败")
	err = sendPasteboardFileURLs(func(session.PasteboardContent) error { return sendErr }, &out)
	if !errors.Is(err, sendErr) || out.Len() != 0 {
		t.Fatalf("错误 = %v，输出 = %q", err, out.String())
	}
}

func TestPasteboardFileURLWithFileCopyMutuallyExclusive(t *testing.T) {
	err := checkFileCopyFlags(false, true, false, false, time.Second, "me", "", time.Second, false, false, false)
	if err == nil || !strings.Contains(err.Error(), "不能与") {
		t.Fatalf("错误 = %v，期望与 -pasteboard 互斥", err)
	}
}

func TestPrintPasteboardExtractedPNG(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	archive := make([]byte, 4)
	pngData := smallPasteboardPNG(t)
	badPNG := []byte("\x89PNG\r\n\x1a\n")
	for _, data := range [][]byte{pngData, badPNG} {
		update := session.Update{PasteboardArchive: archive, PasteboardPNG: data}
		if err := printPasteboardUpdate(&out, 3, update, dir); err != nil {
			t.Fatal(err)
		}
	}
	for _, line := range []string{fmt.Sprintf("提取图片：PNG %d 字节，3×2\n", len(pngData)), "提取图片：PNG 8 字节\n"} {
		if !strings.Contains(out.String(), line) {
			t.Fatalf("输出 %q 缺少 %q", out.String(), line)
		}
	}
	for name, want := range map[string][]byte{"3-extracted.png": pngData, "3-extracted-2.png": badPNG} {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s 内容错误：%v", name, err)
		}
	}
}
