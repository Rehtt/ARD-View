package ui

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Rehtt/ard-view/internal/session"
	"github.com/Rehtt/ard-view/ui/locales"
	"github.com/egoist/mygo/ui"
)

func writeTestFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func uploadPathPayload(p string, nul bool) []byte {
	b := binary.BigEndian.AppendUint32(nil, 4)
	b = binary.BigEndian.AppendUint16(b, uint16(len(p)))
	b = append(b, p...)
	if nul {
		b = append(b, 0)
	}
	return b
}

// expectedUploadMessages 按协议手写期望的上传消息序列，避免与被测构造器共用实现。
func expectedUploadMessages(dir, name string, content []byte) []session.FileCopyMessage {
	out := []session.FileCopyMessage{
		{Sub: 2, Ver: 1, Kind: 2, SID: 2, Arg: 1, Payload: uploadPathPayload(dir, true)},
	}
	stat := make([]byte, 48)
	binary.BigEndian.PutUint32(stat[8:], uint32(len(content)))
	binary.BigEndian.PutUint32(stat[16:], uint32(len(content)))
	binary.BigEndian.PutUint32(stat[24:], 1)
	out = append(out, session.FileCopyMessage{Sub: 0, Ver: 1, Kind: 100, SID: 2, Arg: 1, Payload: stat})

	attr := make([]byte, 100+len(name))
	binary.BigEndian.PutUint32(attr[42:], uint32(len(content)))
	binary.BigEndian.PutUint16(attr[0x5a:], 0o100644)
	binary.BigEndian.PutUint16(attr[0x60:], uint16(len(name)))
	copy(attr[0x64:], name)
	out = append(out, session.FileCopyMessage{Sub: 0, Ver: 1, Kind: 101, SID: 2, Arg: 0x01000000, Payload: attr})

	for off := 0; off < len(content); off += session.FileCopyChunkSize {
		end := min(off+session.FileCopyChunkSize, len(content))
		chunk := append([]byte(nil), content[off:end]...)
		out = append(out, session.FileCopyMessage{Sub: 0, Ver: 1, Kind: 102, SID: 2, Arg: uint32(len(chunk)), Payload: chunk})
	}
	out = append(out, session.FileCopyMessage{Sub: 0, Ver: 1, Kind: 104, SID: 2, Arg: 0})
	return out
}

func sameFileCopyMessage(a, b session.FileCopyMessage) bool {
	return a.Sub == b.Sub && a.Ver == b.Ver && a.Kind == b.Kind && a.SID == b.SID &&
		a.Arg == b.Arg && bytes.Equal(a.Payload, b.Payload)
}

func checkUploadMessages(t *testing.T, got []session.FileCopyMessage, dir, name string, content []byte) {
	t.Helper()
	want := expectedUploadMessages(dir, name, content)
	if len(got) != len(want) {
		t.Fatalf("上传消息数量 = %d，期望 %d：%+v", len(got), len(want), got)
	}
	for i := range want {
		if !sameFileCopyMessage(got[i], want[i]) {
			t.Fatalf("第 %d 条上传消息 = %+v\n期望 %+v", i, got[i], want[i])
		}
	}
}

func fileCopyStatResponse(size uint32) session.FileCopyMessage {
	payload := make([]byte, 48)
	binary.BigEndian.PutUint32(payload[8:], size)
	binary.BigEndian.PutUint32(payload[16:], size)
	binary.BigEndian.PutUint32(payload[24:], 1)
	return session.FileCopyMessage{Sub: 0, Ver: 1, Kind: 100, SID: 2, Arg: 1, Payload: payload}
}

func fileCopyAttrsResponse(name string, size uint32) session.FileCopyMessage {
	payload := make([]byte, 100+len(name))
	binary.BigEndian.PutUint32(payload[42:], size)
	binary.BigEndian.PutUint16(payload[0x5a:], 0o100644)
	binary.BigEndian.PutUint16(payload[0x60:], uint16(len(name)))
	copy(payload[0x64:], name)
	return session.FileCopyMessage{Sub: 0, Ver: 1, Kind: 101, SID: 2, Arg: 0x01000000, Payload: payload}
}

func fileCopyDataResponse(data string) session.FileCopyMessage {
	return session.FileCopyMessage{Sub: 0, Ver: 1, Kind: 102, SID: 2, Arg: uint32(len(data)), Payload: []byte(data)}
}

func fileCopyEndResponse(arg uint32) session.FileCopyMessage {
	return session.FileCopyMessage{Sub: 0, Ver: 1, Kind: 104, SID: 2, Arg: arg}
}

func fileCopyStatusResponse(code uint16, name string) session.FileCopyMessage {
	return session.FileCopyMessage{
		Sub: 0, Ver: 1, Kind: 200, SID: 2,
		Arg:     uint32(code)<<16 | uint32(len(name)),
		Payload: append([]byte(name), 0),
	}
}

func waitFileCopyCalls(t *testing.T, tt *ui.Tester, r *fakeRemote, n int) []session.FileCopyMessage {
	t.Helper()
	until(t, tt, "0x22 发送", func() bool { return len(r.fileCopyCalls()) >= n })
	return r.fileCopyCalls()
}

func frameImage(t *testing.T, tt *ui.Tester, r *fakeRemote) ui.Rect {
	t.Helper()
	return withFrame(t, tt, r, 200, 100)
}

type saveDialogStub struct {
	mu    sync.Mutex
	names []string
	dest  string
	err   error
}

func stubSaveDialog(t *testing.T, dest string, err error) *saveDialogStub {
	t.Helper()
	old := saveFileDialog
	stub := &saveDialogStub{dest: dest, err: err}
	saveFileDialog = func(defaultName string) (string, error) {
		stub.mu.Lock()
		stub.names = append(stub.names, defaultName)
		stub.mu.Unlock()
		return stub.dest, stub.err
	}
	t.Cleanup(func() { saveFileDialog = old })
	return stub
}

func (s *saveDialogStub) namesSnapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.names)
}

func stubOpenDialog(t *testing.T, paths []string, err error) {
	t.Helper()
	old := openFilesDialog
	openFilesDialog = func() ([]string, error) { return paths, err }
	t.Cleanup(func() { openFilesDialog = old })
}

func transferProgress(tt *ui.Tester) (ui.AccessInfo, bool) {
	return tt.AccessByRole(ui.RoleProgress, locales.TransferProgressLabel())
}

func checkTransferProgress(t *testing.T, tt *ui.Tester, want, tol float64) {
	t.Helper()
	info, ok := transferProgress(tt)
	if !ok {
		t.Fatalf("应显示传输进度条：%q", tt.Texts())
	}
	if math.Abs(info.Now-want) > tol {
		t.Fatalf("进度条 = %v，期望 %v（容差 %v）", info.Now, want, tol)
	}
}

func checkNoTransferProgress(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if info, ok := transferProgress(tt); ok {
		t.Fatalf("不应显示传输进度条，实际 Now = %v：%q", info.Now, tt.Texts())
	}
}

func closeTransferDialog(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if err := tt.Click(locales.Close()); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "关闭文件传输弹窗", func() bool {
		return !tt.HasExactText(locales.FileTransferTitle())
	})
}

func checkTransferDialogOpen(t *testing.T, tt *ui.Tester) {
	t.Helper()
	until(t, tt, "文件传输弹窗", func() bool {
		return tt.HasExactText(locales.FileTransferTitle())
	})
	if _, ok := tt.AccessByRole(ui.RoleButton, locales.Close()); !ok {
		t.Fatalf("文件传输弹窗应有关闭按钮：%q", tt.Texts())
	}
}

func openDownloadDialog(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if err := tt.Click(locales.MenuFile()); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem(locales.DownloadFile()); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "下载对话框", func() bool { return tt.HasExactText(locales.DownloadDialogTitle()) })
}

func confirmDownloadDialog(t *testing.T, tt *ui.Tester, remotePath string) {
	t.Helper()
	typeInto(t, tt, locales.DownloadPathLabel(), remotePath)
	if err := tt.Click(locales.DownloadAction()); err != nil {
		t.Fatal(err)
	}
}

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	slices.Sort(names)
	return names
}

func TestFileCopyDropHoverAndUpload(t *testing.T) {
	tmp := t.TempDir()
	path := writeTestFile(t, tmp, "a.txt", "hello world")
	tt, r := connectOK(t)
	defer tt.Close()
	box := frameImage(t, tt, r)

	hint := locales.FileDropHint("/Users/alice/Downloads")
	if !tt.DragFiles(box.Center()) {
		t.Fatal("画面应接受拖入的文件")
	}
	if !tt.HasExactText(hint) {
		t.Fatalf("拖拽悬停应显示上传目录提示 %q，实际：%q", hint, tt.Texts())
	}
	tt.DragFilesOut()
	if tt.HasExactText(hint) {
		t.Fatalf("拖拽离开后提示应消失：%q", tt.Texts())
	}

	if !tt.DropFiles(box.Center(), path) {
		t.Fatal("画面应接受放下的文件")
	}
	if tt.HasExactText(hint) {
		t.Fatalf("放下后悬停提示应消失：%q", tt.Texts())
	}
	calls := waitFileCopyCalls(t, tt, r, 5)
	checkUploadMessages(t, calls, "/Users/alice/Downloads", "a.txt", []byte("hello world"))

	checkTransferDialogOpen(t, tt)
	until(t, tt, "上传等待确认", func() bool { return tt.HasExactText(locales.UploadWaitingConfirm()) })
	if !tt.HasExactText("a.txt") || !tt.HasExactText(locales.SaveLocation("/Users/alice/Downloads/a.txt")) {
		t.Fatalf("上传弹窗应显示文件名和保存地址：%q", tt.Texts())
	}
	checkTransferProgress(t, tt, 1, 1e-9)
	if !tt.HasExactText("100%") {
		t.Fatalf("进度百分比应显示 100%%：%q", tt.Texts())
	}

	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{fileCopyStatusResponse(0, "renamed.txt")}})
	want := locales.UploadSuccess("a.txt", "renamed.txt", "/Users/alice/Downloads")
	until(t, tt, "上传成功状态", func() bool { return tt.HasExactText(want) })
	if tt.HasText("上传失败") {
		t.Fatalf("上传成功不应显示错误：%q", tt.Texts())
	}
	until(t, tt, "上传保存地址更新为最终文件名", func() bool {
		return tt.HasExactText(locales.SaveLocation("/Users/alice/Downloads/renamed.txt"))
	})
	if tt.HasExactText(locales.SaveLocation("/Users/alice/Downloads/a.txt")) {
		t.Fatalf("成功回执后应更新保存地址：%q", tt.Texts())
	}
	checkTransferProgress(t, tt, 1, 1e-9)
	closeTransferDialog(t, tt)
	for _, gone := range []string{
		locales.FileTransferTitle(),
		want,
		locales.SaveLocation("/Users/alice/Downloads/renamed.txt"),
		"100%",
	} {
		if tt.HasExactText(gone) {
			t.Fatalf("关闭弹窗后不应残留 %q：%q", gone, tt.Texts())
		}
	}
	checkNoTransferProgress(t, tt)
}

func TestFileCopyUploadMenuAndCancel(t *testing.T) {
	tmp := t.TempDir()
	path := writeTestFile(t, tmp, "menu.txt", "abc")
	stubOpenDialog(t, []string{path}, nil)
	tt, r := connectOK(t)
	defer tt.Close()
	box := frameImage(t, tt, r)
	_ = box

	if err := tt.Click(locales.MenuFile()); err != nil {
		t.Fatal(err)
	}
	if got := tt.Menu(); !slices.Equal(got, []string{locales.UploadFiles(), locales.DownloadFile()}) {
		t.Fatalf("文件菜单 = %q", got)
	}
	if err := tt.ChooseMenuItem(locales.UploadFiles()); err != nil {
		t.Fatal(err)
	}
	calls := waitFileCopyCalls(t, tt, r, 5)
	checkUploadMessages(t, calls, "/Users/alice/Downloads", "menu.txt", []byte("abc"))
	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{fileCopyStatusResponse(0, "menu.txt")}})
	until(t, tt, "菜单上传成功", func() bool {
		return tt.HasExactText(locales.UploadSuccess("menu.txt", "menu.txt", "/Users/alice/Downloads"))
	})
	checkTransferDialogOpen(t, tt)
	closeTransferDialog(t, tt)

	// 取消选择文件不显示错误、不发消息。
	stubOpenDialog(t, nil, nil)
	if err := tt.Click(locales.MenuFile()); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem(locales.UploadFiles()); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if len(r.fileCopyCalls()) != 5 {
		t.Fatalf("取消选择后不应发送消息，实际 %d 条", len(r.fileCopyCalls()))
	}
	if tt.HasText("对话框失败") || tt.HasExactText(locales.FileTransferTitle()) {
		t.Fatalf("取消不应显示错误或弹窗：%q", tt.Texts())
	}
}

func TestFileCopyUploadMultipleSequential(t *testing.T) {
	tmp := t.TempDir()
	p1 := writeTestFile(t, tmp, "one.txt", "one")
	p2 := writeTestFile(t, tmp, "two.txt", "two")
	tt, r := connectOK(t)
	defer tt.Close()
	box := frameImage(t, tt, r)
	if !tt.DropFiles(box.Center(), p1, p2) {
		t.Fatal("应接受多个文件")
	}
	calls := waitFileCopyCalls(t, tt, r, 5)
	checkUploadMessages(t, calls, "/Users/alice/Downloads", "one.txt", []byte("one"))
	checkTransferDialogOpen(t, tt)
	until(t, tt, "第一个文件保存地址", func() bool {
		return tt.HasExactText(locales.SaveLocation("/Users/alice/Downloads/one.txt"))
	})

	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{fileCopyStatusResponse(0, "one.txt")}})
	calls = waitFileCopyCalls(t, tt, r, 10)
	checkUploadMessages(t, calls[5:], "/Users/alice/Downloads", "two.txt", []byte("two"))

	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{fileCopyStatusResponse(0, "two 2.txt")}})
	want := locales.UploadSuccess("two.txt", "two 2.txt", "/Users/alice/Downloads")
	until(t, tt, "第二个成功", func() bool { return tt.HasExactText(want) })
	until(t, tt, "第二个文件最终保存地址", func() bool {
		return tt.HasExactText(locales.SaveLocation("/Users/alice/Downloads/two 2.txt"))
	})
	if !tt.HasExactText("two.txt") || tt.HasExactText(locales.SaveLocation("/Users/alice/Downloads/one.txt")) {
		t.Fatalf("弹窗应复用并显示第二个文件：%q", tt.Texts())
	}
	checkTransferProgress(t, tt, 1, 1e-9)
	closeTransferDialog(t, tt)
	checkNoTransferProgress(t, tt)
}

func TestFileCopyUploadRejectNonRegularBatch(t *testing.T) {
	tmp := t.TempDir()
	file := writeTestFile(t, tmp, "ok.txt", "ok")
	dir := filepath.Join(tmp, "subdir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	tt, r := connectOK(t)
	defer tt.Close()
	box := frameImage(t, tt, r)

	if !tt.DropFiles(box.Center(), file, dir) {
		t.Fatal("应接受拖放事件")
	}
	until(t, tt, "非普通文件错误", func() bool {
		return tt.HasExactText(locales.UploadNotRegular(dir))
	})
	checkTransferDialogOpen(t, tt)
	checkNoTransferProgress(t, tt)
	if tt.HasExactText(locales.SaveLocation("/Users/alice/Downloads/subdir")) {
		t.Fatalf("预校验错误不应显示保存地址：%q", tt.Texts())
	}
	for i := 0; i < 100; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if got := r.fileCopyCalls(); len(got) != 0 {
		t.Fatalf("整批拒绝时不应发送任何消息，实际 %d 条：%+v", len(got), got)
	}
	closeTransferDialog(t, tt)
	if tt.HasExactText(locales.UploadNotRegular(dir)) {
		t.Fatalf("关闭后错误弹窗应消失：%q", tt.Texts())
	}

	missing := filepath.Join(tmp, "missing.txt")
	if !tt.DropFiles(box.Center(), missing) {
		t.Fatal("应接受拖放事件")
	}
	until(t, tt, "读取失败错误", func() bool { return tt.HasText("上传失败：missing.txt") })
	checkTransferDialogOpen(t, tt)
	checkNoTransferProgress(t, tt)
	for i := 0; i < 100; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if got := r.fileCopyCalls(); len(got) != 0 {
		t.Fatalf("stat 失败时不应发送任何消息，实际 %d 条", len(got))
	}
	closeTransferDialog(t, tt)
}

func TestFileCopyUnsupported(t *testing.T) {
	tmp := t.TempDir()
	path := writeTestFile(t, tmp, "a.txt", "hello")
	tt, r := connectOK(t)
	defer tt.Close()
	r.noFileCopy = true
	box := frameImage(t, tt, r)

	if !tt.DropFiles(box.Center(), path) {
		t.Fatal("应接受拖放事件")
	}
	until(t, tt, "不支持 0x22", func() bool { return tt.HasExactText(locales.FileCopyUnsupported()) })
	checkTransferDialogOpen(t, tt)
	checkNoTransferProgress(t, tt)
	if tt.HasExactText(locales.SaveLocation("/Users/alice/Downloads/a.txt")) {
		t.Fatalf("不支持 0x22 时不应显示保存地址：%q", tt.Texts())
	}
	closeTransferDialog(t, tt)

	if err := tt.Click(locales.MenuFile()); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem(locales.UploadFiles()); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "菜单上传提示不支持", func() bool { return tt.HasExactText(locales.FileCopyUnsupported()) })
	checkTransferDialogOpen(t, tt)
	checkNoTransferProgress(t, tt)
	closeTransferDialog(t, tt)
	if err := tt.Click(locales.MenuFile()); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem(locales.DownloadFile()); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "菜单下载提示不支持", func() bool { return tt.HasExactText(locales.FileCopyUnsupported()) })
	checkTransferDialogOpen(t, tt)
	checkNoTransferProgress(t, tt)
	if tt.HasExactText(locales.DownloadDialogTitle()) {
		t.Fatalf("不支持 0x22 时不应打开下载路径对话框：%q", tt.Texts())
	}
	closeTransferDialog(t, tt)
	for i := 0; i < 100; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if got := r.fileCopyCalls(); len(got) != 0 {
		t.Fatalf("不支持 0x22 时不应发送消息，实际 %d 条", len(got))
	}
}

func TestFileCopyUploadTimeoutDisablesSession(t *testing.T) {
	oldTimeout := fileTransferTimeout
	fileTransferTimeout = 20 * time.Millisecond
	t.Cleanup(func() { fileTransferTimeout = oldTimeout })

	tmp := t.TempDir()
	path := writeTestFile(t, tmp, "a.txt", "hello")
	tt, r := connectOK(t)
	defer tt.Close()
	box := frameImage(t, tt, r)
	if !tt.DropFiles(box.Center(), path) {
		t.Fatal("应接受拖放事件")
	}
	waitFileCopyCalls(t, tt, r, 5)

	timeoutStatus := locales.UploadFailed("a.txt", locales.FileCopyTimeout())
	until(t, tt, "上传超时", func() bool { return tt.HasExactText(timeoutStatus) })
	checkTransferDialogOpen(t, tt)
	checkTransferProgress(t, tt, 1, 1e-9)
	if !tt.HasExactText(locales.SaveLocation("/Users/alice/Downloads/a.txt")) {
		t.Fatalf("已开始的上传失败应保留保存地址：%q", tt.Texts())
	}

	// 迟到的成功状态不能改变结果。
	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{fileCopyStatusResponse(0, "renamed.txt")}})
	for i := 0; i < 100; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if !tt.HasExactText(timeoutStatus) || tt.HasText("renamed.txt") {
		t.Fatalf("迟到状态不应改变超时结果：%q", tt.Texts())
	}
	closeTransferDialog(t, tt)

	// 后续拖入不再发送 0x22，只提示重连。
	if !tt.DropFiles(box.Center(), path) {
		t.Fatal("应接受拖放事件")
	}
	until(t, tt, "后续拖入提示重连", func() bool { return tt.HasExactText(locales.FileCopyDisabled()) })
	checkTransferDialogOpen(t, tt)
	checkNoTransferProgress(t, tt)
	for i := 0; i < 100; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if got := r.fileCopyCalls(); len(got) != 5 {
		t.Fatalf("超时后不应再发送 0x22，实际 %d 条", len(got))
	}
	closeTransferDialog(t, tt)

	// 菜单上传同样不再发送。
	stubOpenDialog(t, []string{path}, nil)
	if err := tt.Click(locales.MenuFile()); err != nil {
		t.Fatal(err)
	}
	if err := tt.ChooseMenuItem(locales.UploadFiles()); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "菜单上传提示重连", func() bool { return tt.HasExactText(locales.FileCopyDisabled()) })
	checkTransferDialogOpen(t, tt)
	checkNoTransferProgress(t, tt)
	for i := 0; i < 100; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if got := r.fileCopyCalls(); len(got) != 5 {
		t.Fatalf("禁用后菜单上传也不应发送 0x22，实际 %d 条", len(got))
	}
	closeTransferDialog(t, tt)
}

func TestFileCopyDownloadDialogAndSuccess(t *testing.T) {
	tmp := t.TempDir()
	dest := filepath.Join(tmp, "saved.txt")
	save := stubSaveDialog(t, dest, nil)
	tt, r := connectOK(t)
	defer tt.Close()
	frameImage(t, tt, r)

	openDownloadDialog(t, tt)
	if err := tt.Click(locales.DownloadAction()); err != nil {
		t.Fatal(err)
	}
	if !tt.HasExactText(locales.ErrDownloadPathEmpty()) || !tt.HasExactText(locales.DownloadDialogTitle()) {
		t.Fatalf("空路径错误应留在对话框内：%q", tt.Texts())
	}
	if len(r.fileCopyCalls()) != 0 || len(save.namesSnapshot()) != 0 {
		t.Fatal("校验失败不应发送消息或打开保存对话框")
	}

	typeInto(t, tt, locales.DownloadPathLabel(), "relative/path.txt")
	if err := tt.Click(locales.DownloadAction()); err != nil {
		t.Fatal(err)
	}
	if !tt.HasExactText(locales.ErrDownloadPathAbsolute()) || !tt.HasExactText(locales.DownloadDialogTitle()) {
		t.Fatalf("相对路径错误应留在对话框内：%q", tt.Texts())
	}
	if len(r.fileCopyCalls()) != 0 || len(save.namesSnapshot()) != 0 {
		t.Fatal("相对路径校验失败不应发送消息或打开保存对话框")
	}

	clearField(t, tt, locales.DownloadPathLabel())
	confirmDownloadDialog(t, tt, "/Users/alice/Documents/report.txt")
	until(t, tt, "保存对话框收到默认文件名", func() bool { return len(save.namesSnapshot()) == 1 })
	if got := save.namesSnapshot(); got[0] != "report.txt" {
		t.Fatalf("保存对话框默认文件名 = %q，期望 report.txt", got)
	}
	if tt.HasExactText(locales.DownloadDialogTitle()) {
		t.Fatalf("确认合法后对话框应关闭：%q", tt.Texts())
	}

	calls := waitFileCopyCalls(t, tt, r, 1)
	wantStart := session.FileCopyMessage{
		Sub: 2, Ver: 1, Kind: 1, SID: 2, Arg: 1,
		Payload: uploadPathPayload("/Users/alice/Documents/report.txt", false),
	}
	if !sameFileCopyMessage(calls[0], wantStart) {
		t.Fatalf("StartFileSend = %+v\n期望 %+v", calls[0], wantStart)
	}
	if bytes.HasSuffix(calls[0].Payload, []byte{0}) {
		t.Fatal("StartFileSend 路径末尾不应有 NUL")
	}

	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{
		fileCopyStatResponse(11),
		fileCopyAttrsResponse("report.txt", 11),
	}})
	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{fileCopyDataResponse("hello ")}})
	checkTransferDialogOpen(t, tt)
	until(t, tt, "下载进度", func() bool {
		info, ok := transferProgress(tt)
		return ok && math.Abs(info.Now-0.54) < 0.005
	})
	checkTransferProgress(t, tt, 0.54, 0.005)
	if !tt.HasExactText("54%") || !tt.HasExactText("report.txt") ||
		!tt.HasExactText(locales.DownloadInProgress()) ||
		!tt.HasExactText(locales.SaveLocation(dest)) {
		t.Fatalf("下载弹窗应显示进度、文件名、状态和保存地址：%q", tt.Texts())
	}
	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{
		fileCopyDataResponse("world"),
		fileCopyEndResponse(0),
	}})

	until(t, tt, "下载成功", func() bool { return tt.HasExactText(locales.DownloadSuccess(dest)) })
	if !tt.HasExactText(locales.SaveLocation(dest)) {
		t.Fatalf("下载成功弹窗应显示保存地址：%q", tt.Texts())
	}
	checkTransferProgress(t, tt, 1, 1e-9)
	if !tt.HasExactText("100%") {
		t.Fatalf("下载成功应显示 100%%：%q", tt.Texts())
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != "hello world" {
		t.Fatalf("下载内容 = %q, %v", got, err)
	}
	if got := dirEntries(t, tmp); !slices.Equal(got, []string{"saved.txt"}) {
		t.Fatalf("临时文件应清理，目录内容 = %q", got)
	}
	closeTransferDialog(t, tt)
	if tt.HasExactText(locales.SaveLocation(dest)) || tt.HasExactText(locales.DownloadSuccess(dest)) {
		t.Fatalf("关闭弹窗后不应残留下载状态：%q", tt.Texts())
	}
}

func TestFileCopyDownloadCloseKeepsTransfer(t *testing.T) {
	tmp := t.TempDir()
	dest := filepath.Join(tmp, "saved.txt")
	save := stubSaveDialog(t, dest, nil)
	tt, r := connectOK(t)
	defer tt.Close()
	frameImage(t, tt, r)
	startTestDownload(t, tt, r, save, "/Users/alice/Documents/f.txt", dest)

	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{
		fileCopyStatResponse(11),
		fileCopyDataResponse("hello "),
	}})
	checkTransferDialogOpen(t, tt)
	until(t, tt, "中间进度", func() bool {
		info, ok := transferProgress(tt)
		return ok && math.Abs(info.Now-0.54) < 0.005
	})
	if err := tt.Click(locales.Close()); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "关闭弹窗", func() bool {
		return !tt.HasExactText(locales.FileTransferTitle())
	})
	checkNoTransferProgress(t, tt)

	// 传送下一段数据；关闭期间的进度更新不应重新打开弹窗，也不应取消传输。
	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{fileCopyDataResponse("world")}})
	until(t, tt, "临时文件继续写入", func() bool {
		matches, _ := filepath.Glob(filepath.Join(tmp, ".ard-download-*"))
		if len(matches) != 1 {
			return false
		}
		info, err := os.Stat(matches[0])
		return err == nil && info.Size() == 11
	})
	for i := 0; i < 100; i++ {
		tt.Frame()
		if tt.HasExactText(locales.FileTransferTitle()) {
			t.Fatalf("弹窗关闭期间的进度更新不应重新打开弹窗：%q", tt.Texts())
		}
		runtime.Gosched()
	}
	checkNoTransferProgress(t, tt)

	// 终态事件重新打开弹窗显示结果。
	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{fileCopyEndResponse(0)}})
	until(t, tt, "完成后重新打开弹窗", func() bool {
		return tt.HasExactText(locales.FileTransferTitle()) &&
			tt.HasExactText(locales.DownloadSuccess(dest))
	})
	if !tt.HasExactText(locales.SaveLocation(dest)) {
		t.Fatalf("重新打开的弹窗应显示最终保存地址：%q", tt.Texts())
	}
	checkTransferProgress(t, tt, 1, 1e-9)
	if got, err := os.ReadFile(dest); err != nil || string(got) != "hello world" {
		t.Fatalf("下载内容 = %q，%v", got, err)
	}
	if got := dirEntries(t, tmp); !slices.Equal(got, []string{"saved.txt"}) {
		t.Fatalf("临时文件应清理，目录内容 = %q", got)
	}
}

func startTestDownload(t *testing.T, tt *ui.Tester, r *fakeRemote, save *saveDialogStub, remotePath, dest string) {
	t.Helper()
	openDownloadDialog(t, tt)
	confirmDownloadDialog(t, tt, remotePath)
	until(t, tt, "保存对话框", func() bool { return len(save.namesSnapshot()) >= 1 })
	waitFileCopyCalls(t, tt, r, 1)
}

func checkFailedDownloadLeavesOriginal(t *testing.T, tmp, dest string) {
	t.Helper()
	if got, err := os.ReadFile(dest); err != nil || string(got) != "original" {
		t.Fatalf("失败后原文件应保持不变，内容 = %q, %v", got, err)
	}
	if got := dirEntries(t, tmp); !slices.Equal(got, []string{"dest.txt"}) {
		t.Fatalf("失败后不应残留临时文件，目录内容 = %q", got)
	}
}

func TestFileCopyDownloadFailuresKeepOriginal(t *testing.T) {
	const remotePath = "/Users/alice/Documents/f.txt"
	const base = "f.txt"

	t.Run("End 状态非零", func(t *testing.T) {
		tmp := t.TempDir()
		dest := writeTestFile(t, tmp, "dest.txt", "original")
		save := stubSaveDialog(t, dest, nil)
		tt, r := connectOK(t)
		defer tt.Close()
		frameImage(t, tt, r)
		startTestDownload(t, tt, r, save, remotePath, dest)

		sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{
			fileCopyStatResponse(5),
			fileCopyDataResponse("hello"),
			fileCopyEndResponse(3),
		}})
		want := locales.DownloadFailed(base, locales.FileCopyEndError(3))
		until(t, tt, "End 失败", func() bool { return tt.HasExactText(want) })
		checkTransferDialogOpen(t, tt)
		checkTransferProgress(t, tt, 1, 1e-9)
		if !tt.HasExactText(locales.SaveLocation(dest)) {
			t.Fatalf("下载失败应保留保存地址：%q", tt.Texts())
		}
		checkFailedDownloadLeavesOriginal(t, tmp, dest)
	})

	t.Run("大小不符", func(t *testing.T) {
		tmp := t.TempDir()
		dest := writeTestFile(t, tmp, "dest.txt", "original")
		save := stubSaveDialog(t, dest, nil)
		tt, r := connectOK(t)
		defer tt.Close()
		frameImage(t, tt, r)
		startTestDownload(t, tt, r, save, remotePath, dest)

		sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{
			fileCopyStatResponse(10),
			fileCopyDataResponse("short"),
			fileCopyEndResponse(0),
		}})
		want := locales.DownloadFailed(base, locales.FileCopySizeMismatch(10, 5))
		until(t, tt, "大小不符", func() bool { return tt.HasExactText(want) })
		checkTransferProgress(t, tt, 0.5, 1e-9)
		if !tt.HasExactText(locales.SaveLocation(dest)) {
			t.Fatalf("下载失败应保留保存地址：%q", tt.Texts())
		}
		checkFailedDownloadLeavesOriginal(t, tmp, dest)
	})

	t.Run("超过大小继续读到 End", func(t *testing.T) {
		tmp := t.TempDir()
		dest := writeTestFile(t, tmp, "dest.txt", "original")
		save := stubSaveDialog(t, dest, nil)
		tt, r := connectOK(t)
		defer tt.Close()
		frameImage(t, tt, r)
		startTestDownload(t, tt, r, save, remotePath, dest)

		sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{
			fileCopyStatResponse(2),
			fileCopyDataResponse("abc"),
		}})
		for i := 0; i < 100; i++ {
			tt.Frame()
			runtime.Gosched()
		}
		if tt.HasText("下载失败") {
			t.Fatalf("尚未收到 End 时不应结束并报错：%q", tt.Texts())
		}
		sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{fileCopyEndResponse(0)}})
		want := locales.DownloadFailed(base, locales.FileCopySizeExceeded())
		until(t, tt, "超过大小失败", func() bool { return tt.HasExactText(want) })
		checkTransferProgress(t, tt, 0, 1e-9)
		checkFailedDownloadLeavesOriginal(t, tmp, dest)
	})

	t.Run("状态错误", func(t *testing.T) {
		tmp := t.TempDir()
		dest := writeTestFile(t, tmp, "dest.txt", "original")
		save := stubSaveDialog(t, dest, nil)
		tt, r := connectOK(t)
		defer tt.Close()
		frameImage(t, tt, r)
		startTestDownload(t, tt, r, save, remotePath, dest)

		sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{
			fileCopyStatusResponse(9, base),
		}})
		want := locales.DownloadFailed(base, locales.FileCopyStatusError(9))
		until(t, tt, "状态错误", func() bool { return tt.HasExactText(want) })
		checkTransferProgress(t, tt, 0, 1e-9)
		if !tt.HasExactText(locales.SaveLocation(dest)) {
			t.Fatalf("下载失败应保留保存地址：%q", tt.Texts())
		}
		checkFailedDownloadLeavesOriginal(t, tmp, dest)
	})
}

func TestFileCopyDownloadTimeoutDisablesSession(t *testing.T) {
	oldTimeout := fileTransferTimeout
	fileTransferTimeout = 20 * time.Millisecond
	t.Cleanup(func() { fileTransferTimeout = oldTimeout })

	tmp := t.TempDir()
	dest := writeTestFile(t, tmp, "dest.txt", "original")
	save := stubSaveDialog(t, dest, nil)
	tt, r := connectOK(t)
	defer tt.Close()
	frameImage(t, tt, r)
	startTestDownload(t, tt, r, save, "/Users/alice/Documents/f.txt", dest)

	want := locales.DownloadFailed("f.txt", locales.FileCopyTimeout())
	until(t, tt, "下载超时", func() bool { return tt.HasExactText(want) })
	checkTransferDialogOpen(t, tt)
	checkTransferProgress(t, tt, 0, 1e-9)
	if !tt.HasExactText(locales.SaveLocation(dest)) {
		t.Fatalf("下载超时应保留保存地址：%q", tt.Texts())
	}
	checkFailedDownloadLeavesOriginal(t, tmp, dest)

	// 迟到的 End 不影响结果。
	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{
		fileCopyStatResponse(0), fileCopyEndResponse(0),
	}})
	for i := 0; i < 100; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if !tt.HasExactText(want) || tt.HasText("已下载到") {
		t.Fatalf("迟到消息不应改变超时结果：%q", tt.Texts())
	}
	closeTransferDialog(t, tt)

	// 后续下载不再发消息，提示重连。
	openDownloadDialog(t, tt)
	confirmDownloadDialog(t, tt, "/Users/alice/Documents/second.txt")
	until(t, tt, "第二次保存对话框", func() bool { return len(save.namesSnapshot()) == 2 })
	until(t, tt, "下载禁用提示", func() bool { return tt.HasExactText(locales.FileCopyDisabled()) })
	checkTransferDialogOpen(t, tt)
	checkNoTransferProgress(t, tt)
	for i := 0; i < 100; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if got := r.fileCopyCalls(); len(got) != 1 {
		t.Fatalf("超时后不应再发送 0x22，实际 %d 条", len(got))
	}
	checkFailedDownloadLeavesOriginal(t, tmp, dest)
	closeTransferDialog(t, tt)
}

func TestFileCopySaveDialogCancel(t *testing.T) {
	save := stubSaveDialog(t, "", nil)
	tt, r := connectOK(t)
	defer tt.Close()
	frameImage(t, tt, r)
	openDownloadDialog(t, tt)
	confirmDownloadDialog(t, tt, "/Users/alice/Documents/f.txt")
	until(t, tt, "保存对话框取消", func() bool { return len(save.namesSnapshot()) == 1 })
	for i := 0; i < 100; i++ {
		tt.Frame()
		runtime.Gosched()
	}
	if len(r.fileCopyCalls()) != 0 {
		t.Fatalf("取消保存不应开始下载，实际 %d 条消息", len(r.fileCopyCalls()))
	}
	if tt.HasText("下载失败") || tt.HasExactText(locales.FileTransferTitle()) {
		t.Fatalf("取消保存不应显示错误或弹窗：%q", tt.Texts())
	}
}

func TestFileCopySaveDialogError(t *testing.T) {
	stubSaveDialog(t, "", errors.New("disk"))
	tt, r := connectOK(t)
	defer tt.Close()
	frameImage(t, tt, r)
	openDownloadDialog(t, tt)
	confirmDownloadDialog(t, tt, "/Users/alice/Documents/f.txt")
	until(t, tt, "保存对话框错误", func() bool {
		return tt.HasExactText(locales.DownloadFailed("f.txt", "disk"))
	})
	checkTransferDialogOpen(t, tt)
	checkNoTransferProgress(t, tt)
	if len(r.fileCopyCalls()) != 0 {
		t.Fatal("保存对话框出错不应开始下载")
	}
	closeTransferDialog(t, tt)
	if tt.HasExactText(locales.DownloadFailed("f.txt", "disk")) {
		t.Fatalf("关闭后错误弹窗应消失：%q", tt.Texts())
	}
}

func TestFileCopyDisconnectCleansTempFile(t *testing.T) {
	tmp := t.TempDir()
	dest := writeTestFile(t, tmp, "dest.txt", "original")
	save := stubSaveDialog(t, dest, nil)
	tt, r := connectOK(t)
	defer tt.Close()
	frameImage(t, tt, r)
	startTestDownload(t, tt, r, save, "/Users/alice/Documents/f.txt", dest)

	// 写入一部分数据，等临时文件出现后再断开。
	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{
		fileCopyStatResponse(10),
		fileCopyDataResponse("hello"),
	}})
	checkTransferDialogOpen(t, tt)
	until(t, tt, "进度 50%", func() bool {
		info, ok := transferProgress(tt)
		return ok && math.Abs(info.Now-0.5) < 1e-9
	})
	if !tt.HasExactText("50%") || !tt.HasExactText(locales.SaveLocation(dest)) {
		t.Fatalf("下载中应显示百分比和保存地址：%q", tt.Texts())
	}
	if got := dirEntries(t, tmp); len(got) != 2 {
		t.Fatalf("下载中应有临时文件，目录内容 = %q", got)
	}
	// 关闭弹窗不会取消传输，之后仍可操作主界面。
	closeTransferDialog(t, tt)
	if err := tt.Click(locales.Disconnect()); err != nil {
		t.Fatal(err)
	}
	<-r.closed
	until(t, tt, "断开后清理临时文件", func() bool {
		return slices.Equal(dirEntries(t, tmp), []string{"dest.txt"})
	})
	checkFailedDownloadLeavesOriginal(t, tmp, dest)
	if !tt.HasExactText("保存的设备") {
		t.Fatalf("断开后应回到设备页：%q", tt.Texts())
	}
}

func TestFileCopyTesterCloseCleansTempFile(t *testing.T) {
	tmp := t.TempDir()
	dest := writeTestFile(t, tmp, "dest.txt", "original")
	save := stubSaveDialog(t, dest, nil)
	tt, r := connectOK(t)
	frameImage(t, tt, r)
	startTestDownload(t, tt, r, save, "/Users/alice/Documents/f.txt", dest)

	tt.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if slices.Equal(dirEntries(t, tmp), []string{"dest.txt"}) {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("关闭窗口后临时文件未清理，目录内容 = %q", dirEntries(t, tmp))
}
