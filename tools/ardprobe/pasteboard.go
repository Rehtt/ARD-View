package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Rehtt/ard-view/internal/session"
)

// 0x1f file URL 探针只发送这一个固定路径，不读取本地文件，也不提供任意路径参数。
const pasteboardProbeFileA = "/private/tmp/ard-clip-a.txt"

func checkPasteboardFlags(wait time.Duration, dumpDir, sendPath string, sendFileURL bool, user, snapshot string, hp, adaptive, click bool) error {
	if wait < 0 {
		return errors.New("-pasteboard 不能为负数")
	}
	if wait == 0 && dumpDir != "" {
		return errors.New("-pasteboard-dump 必须同时指定正时长的 -pasteboard")
	}
	if wait == 0 && sendPath != "" {
		return errors.New("-pasteboard-send 必须同时指定正时长的 -pasteboard")
	}
	if wait == 0 && sendFileURL {
		return errors.New("-pasteboard-send-fileurl 必须同时指定正时长的 -pasteboard")
	}
	if sendPath != "" && sendFileURL {
		return errors.New("-pasteboard-send-fileurl 与 -pasteboard-send 不能同用")
	}
	if wait > 0 && (user == "" || snapshot != "" || hp || adaptive || click) {
		return errors.New("-pasteboard 需要 -user，且不能与 -snapshot、-hp、-adaptive、-click 同用")
	}
	return nil
}

func probePasteboard(conn net.Conn, user string, wait time.Duration, dumpDir, sendPath string, sendFileURL bool, out io.Writer) error {
	password, err := readPassword()
	if err != nil {
		return err
	}
	sess, err := session.ConnectWith(conn, user, password, session.Options{})
	if err != nil {
		return err
	}
	if err := conn.SetDeadline(time.Now().Add(wait)); err != nil {
		return fmt.Errorf("设置剪贴板监听超时：%w", err)
	}
	info := sess.ServerInit()
	if !info.Accepts(0x0b) || !info.Accepts(0x1f) {
		return errors.New("服务端不接受剪贴板消息 0x0b/0x1f")
	}
	if dumpDir != "" {
		if err := os.MkdirAll(dumpDir, 0700); err != nil {
			return fmt.Errorf("创建剪贴板导出目录：%w", err)
		}
	}
	if sendPath != "" {
		if err := sendPasteboardPNG(sendPath, sess.SendPasteboard, out); err != nil {
			return err
		}
	}
	if sendFileURL {
		if err := sendPasteboardFileURLs(sess.SendPasteboard, out); err != nil {
			return err
		}
	}
	count, err := listenPasteboard(sess, dumpDir, &diagnostics{out: out})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "共收到 %d 条剪贴板消息\n", count)
	return err
}

func sendPasteboardPNG(path string, send func(session.PasteboardContent) error, out io.Writer) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("读取剪贴板图片：%w", err)
	}
	if _, err := png.DecodeConfig(bytes.NewReader(data)); err != nil {
		return fmt.Errorf("文件 %q 不是有效的 PNG：%w", path, err)
	}
	if err := send(session.PasteboardContent{PNG: data}); err != nil {
		return fmt.Errorf("发送剪贴板图片：%w", err)
	}
	_, err = fmt.Fprintf(out, "已发送 PNG %d 字节到 Mac 剪贴板，请在 Mac 上粘贴验证\n", len(data))
	return err
}

func sendPasteboardFileURLs(send func(session.PasteboardContent) error, out io.Writer) error {
	files := []string{pasteboardProbeFileA}
	if err := send(session.PasteboardContent{Files: files}); err != nil {
		return fmt.Errorf("发送剪贴板 file URL：%w", err)
	}
	_, err := fmt.Fprintf(out, "已把单个 file URL 写入 Mac 剪贴板（%s），请在 Mac 上检查 osascript -e 'clipboard info' 并到 Finder 目标文件夹按 Cmd+V 验证\n", files[0])
	return err
}

func listenPasteboard(sess *session.Session, dumpDir string, diag *diagnostics) (int, error) {
	count := 0
	fetch := true
	for {
		if fetch {
			if err := sess.FetchPasteboard(); err != nil {
				return count, pasteboardNetworkError(err)
			}
		}
		update, err := sess.ReadUpdate()
		if err != nil {
			return count, pasteboardNetworkError(err)
		}
		if err := diag.printUpdate(update); err != nil {
			return count, err
		}
		fetch = slices.Contains(update.MiscStatus, 2)
		if update.PasteboardArchive == nil && !update.PasteboardTooLarge && update.Pasteboard == nil {
			continue
		}
		count++
		if err := printPasteboardUpdate(diag.out, count, update, dumpDir); err != nil {
			return count, err
		}
	}
}

func pasteboardNetworkError(err error) error {
	var netErr net.Error
	if errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return nil
	}
	return err
}

func printPasteboardUpdate(out io.Writer, sequence int, update session.Update, dumpDir string) error {
	archive := update.PasteboardArchive
	if archive == nil {
		if update.PasteboardTooLarge {
			_, err := fmt.Fprintf(out, "剪贴板 #%d：剪贴板超过上限，已丢弃\n", sequence)
			return err
		}
		_, err := fmt.Fprintf(out, "剪贴板 #%d：剪贴板为空\n", sequence)
		return err
	}
	items, err := session.ParsePasteboardArchive(archive)
	if err != nil {
		return fmt.Errorf("解析剪贴板 #%d：%w", sequence, err)
	}
	if _, err := fmt.Fprintf(out, "剪贴板 #%d：归档 %d 字节，%d 个 item\n", sequence, len(archive), len(items)); err != nil {
		return err
	}
	for index, item := range items {
		if _, err := fmt.Fprintf(out, "  item%d：%d 个 flavor\n", index+1, len(item.Flavors)); err != nil {
			return err
		}
		for _, flavor := range item.Flavors {
			if _, err := fmt.Fprintf(out, "    %q：reserved=%d，%d 个 tag，数据 %d 字节，前 16 字节 hex=%x\n",
				flavor.Name, flavor.Reserved, len(flavor.Tags), len(flavor.Data), flavor.Data[:min(16, len(flavor.Data))]); err != nil {
				return err
			}
			for _, tag := range flavor.Tags {
				if _, err := fmt.Fprintf(out, "      tag %s = %s\n", formatPasteboardTag(tag.Key, len(tag.Key)), formatPasteboardTag(tag.Value, 64)); err != nil {
					return err
				}
			}
			if dumpDir != "" {
				if err := dumpPasteboardFlavor(dumpDir, sequence, index+1, flavor); err != nil {
					return err
				}
			}
		}
	}
	if update.PasteboardPNG != nil {
		return printPasteboardImage(out, sequence, update.PasteboardPNG, dumpDir)
	}
	return nil
}

func printPasteboardImage(out io.Writer, sequence int, data []byte, dumpDir string) error {
	line := fmt.Sprintf("提取图片：PNG %d 字节", len(data))
	if config, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		line += fmt.Sprintf("，%d×%d", config.Width, config.Height)
	}
	if _, err := fmt.Fprintln(out, line); err != nil {
		return err
	}
	if dumpDir != "" {
		return dumpPasteboardFile(dumpDir, fmt.Sprintf("%d-extracted", sequence), ".png", data)
	}
	return nil
}

func formatPasteboardTag(data []byte, limit int) string {
	length := len(data)
	end := min(length, limit)
	printable := utf8.Valid(data) && bytes.IndexFunc(data, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
	if printable && end < length {
		for end > 0 && !utf8.RuneStart(data[end]) {
			end--
		}
	}
	text := string(data[:end])
	if !printable {
		text = "hex:" + hex.EncodeToString(data[:end])
	}
	if length > limit {
		text += fmt.Sprintf("…（共 %d 字节，已截断）", length)
	}
	return text
}

var invalidPasteboardFilenameChar = regexp.MustCompile(`[^A-Za-z0-9._-]`)

func pasteboardDumpStem(sequence, item int, name string) string {
	return fmt.Sprintf("%d-item%d-%s", sequence, item, invalidPasteboardFilenameChar.ReplaceAllString(name, "_"))
}

func dumpPasteboardFlavor(dir string, sequence, item int, flavor session.PasteboardFlavor) error {
	return dumpPasteboardFile(dir, pasteboardDumpStem(sequence, item, flavor.Name), ".bin", flavor.Data)
}

func dumpPasteboardFile(dir, stem, ext string, data []byte) error {
	filename := filepath.Join(dir, stem+ext)
	for suffix := 2; ; suffix++ {
		file, err := os.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if errors.Is(err, os.ErrExist) {
			filename = filepath.Join(dir, fmt.Sprintf("%s-%d%s", stem, suffix, ext))
			continue
		}
		if err != nil {
			return fmt.Errorf("创建剪贴板导出文件：%w", err)
		}
		_, writeErr := file.Write(data)
		if err := errors.Join(writeErr, file.Close()); err != nil {
			return fmt.Errorf("写入剪贴板导出文件：%w", err)
		}
		return nil
	}
}
