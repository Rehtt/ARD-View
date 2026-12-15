package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Rehtt/ard-view/internal/session"
)

func TestFileCopyStartSend(t *testing.T) {
	if fileCopyProbePath != "/private/tmp/ard-0x22-probe.txt" || fileCopyProbeName != "ard-0x22-probe.txt" ||
		fileCopyProbeDir != "/private/tmp" {
		t.Fatalf("固定路径常量被改动：%s / %s / %s", fileCopyProbeDir, fileCopyProbeName, fileCopyProbePath)
	}
	m := fileCopyStartSend(fileCopyProbePath)
	if m.Sub != 0x02 || m.Ver != 1 || m.Kind != 1 || m.SID != 2 || m.Arg != 1 {
		t.Fatalf("StartFileSend 头部不符：%+v", m)
	}
	payload := m.Payload
	if len(payload) != 6+len(fileCopyProbePath) || binary.BigEndian.Uint32(payload[:4]) != 4 ||
		binary.BigEndian.Uint16(payload[4:6]) != uint16(len(fileCopyProbePath)) ||
		string(payload[6:]) != fileCopyProbePath {
		t.Fatalf("StartFileSend payload 不符：%x", payload)
	}
}

func TestFileCopyUploadMessages(t *testing.T) {
	content := make([]byte, fileCopyChunkSize+1234)
	for i := range content {
		content[i] = byte(i * 7)
	}
	const name = "ard-0x22-probe.txt"
	msgs := fileCopyUploadMessages(fileCopyProbeDir, content, name)
	if len(msgs) != 6 {
		t.Fatalf("消息条数 = %d，期望 6", len(msgs))
	}

	start := msgs[0]
	if start.Sub != 2 || start.Ver != 1 || start.Kind != 2 || start.SID != 2 || start.Arg != 1 {
		t.Fatalf("StartFileReceive 头部不符：%+v", start)
	}
	if len(start.Payload) != 4+2+len(fileCopyProbeDir)+1 ||
		string(start.Payload[6:len(start.Payload)-1]) != fileCopyProbeDir ||
		start.Payload[len(start.Payload)-1] != 0x00 ||
		binary.BigEndian.Uint32(start.Payload[:4]) != 4 ||
		binary.BigEndian.Uint16(start.Payload[4:6]) != uint16(len(fileCopyProbeDir)) {
		t.Fatalf("StartFileReceive payload 不符：%x", start.Payload)
	}

	stat := msgs[1]
	if stat.Sub != 0 || stat.Ver != 1 || stat.Kind != 100 || stat.SID != 2 || stat.Arg != 1 || len(stat.Payload) != 48 {
		t.Fatalf("Stat 头部不符：%+v", stat)
	}
	if binary.BigEndian.Uint32(stat.Payload[8:]) != uint32(len(content)) ||
		binary.BigEndian.Uint32(stat.Payload[16:]) != uint32(len(content)) ||
		binary.BigEndian.Uint32(stat.Payload[24:]) != 1 {
		t.Fatalf("Stat payload 不符：%x", stat.Payload)
	}

	attr := msgs[2]
	if attr.Sub != 0 || attr.Ver != 1 || attr.Kind != 101 || attr.SID != 2 || attr.Arg != 0x01000000 ||
		len(attr.Payload) != 100+len(name) {
		t.Fatalf("Attributes 头部不符：%+v", attr)
	}
	if binary.BigEndian.Uint32(attr.Payload[42:]) != uint32(len(content)) ||
		binary.BigEndian.Uint16(attr.Payload[0x5a:]) != 0o100644 ||
		binary.BigEndian.Uint16(attr.Payload[0x60:]) != uint16(len(name)) ||
		string(attr.Payload[0x64:]) != name {
		t.Fatalf("Attributes payload 不符：%x", attr.Payload)
	}

	data1, data2 := msgs[3], msgs[4]
	if data1.Sub != 0 || data1.Ver != 1 || data1.Kind != 102 || data1.SID != 2 || data1.Arg != fileCopyChunkSize ||
		!bytes.Equal(data1.Payload, content[:fileCopyChunkSize]) {
		t.Fatalf("第一块数据不符：kind=%d arg=%d len=%d", data1.Kind, data1.Arg, len(data1.Payload))
	}
	if data2.Kind != 102 || data2.Arg != 1234 || !bytes.Equal(data2.Payload, content[fileCopyChunkSize:]) {
		t.Fatalf("第二块数据不符：kind=%d arg=%d len=%d", data2.Kind, data2.Arg, len(data2.Payload))
	}

	end := msgs[5]
	if end.Sub != 0 || end.Ver != 1 || end.Kind != 104 || end.SID != 2 || end.Arg != 0 || len(end.Payload) != 0 {
		t.Fatalf("End 头部不符：%+v", end)
	}

	small := fileCopyUploadMessages(fileCopyProbeDir, []byte("abc"), name)
	var kinds []uint16
	for _, m := range small {
		kinds = append(kinds, m.Kind)
	}
	if fmt.Sprint(kinds) != "[2 100 101 102 104]" {
		t.Fatalf("小文件 kind 序列 = %v", kinds)
	}
}

func TestReadFileCopyDownload(t *testing.T) {
	updates := []session.Update{
		{},
		{FileCopy: []session.FileCopyMessage{{Kind: 100, Payload: make([]byte, 48)}, {Kind: 102, Payload: []byte("abc")}}},
		{FileCopy: []session.FileCopyMessage{{Kind: 101, Payload: []byte{1, 2, 3}}}},
		{FileCopy: []session.FileCopyMessage{{Kind: 102, Payload: []byte("def")}, {Kind: 104}}},
	}
	next := func() (session.Update, error) {
		if len(updates) == 0 {
			t.Fatal("收到 104 后不应继续读取")
		}
		u := updates[0]
		updates = updates[1:]
		return u, nil
	}
	var out bytes.Buffer
	got, err := readFileCopyDownload(next, &out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Data) != "abcdef" || !got.Done {
		t.Fatalf("聚合结果 = %q，Done=%v", got.Data, got.Done)
	}
	for _, want := range []string{
		"收到 0x22：kind=102（Data）", "sid=0，arg=0，payload 3 字节",
		"kind=101（Attributes）", "payload 前 3 字节 hex=010203",
		"kind=104（End）", "payload 0 字节",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("输出缺少 %q：\n%s", want, out.String())
		}
	}
}

func TestReadFileCopyDownloadTimeout(t *testing.T) {
	timeouts := []error{
		fmt.Errorf("读取服务端消息：%w", os.ErrDeadlineExceeded),
		fakeTimeoutError{},
	}
	for _, timeoutErr := range timeouts {
		updates := []session.Update{{FileCopy: []session.FileCopyMessage{{Kind: 102, Payload: []byte("partial")}}}}
		next := func() (session.Update, error) {
			if len(updates) > 0 {
				u := updates[0]
				updates = updates[1:]
				return u, nil
			}
			return session.Update{}, timeoutErr
		}
		var out bytes.Buffer
		got, err := readFileCopyDownload(next, &out)
		if err == nil || !strings.Contains(err.Error(), "超时") || !strings.Contains(err.Error(), "已收到 7 字节") {
			t.Fatalf("错误 %v，期望超时并说明已收到 7 字节", err)
		}
		if string(got.Data) != "partial" || got.Done {
			t.Fatalf("聚合结果 = %q，Done=%v", got.Data, got.Done)
		}
		if !strings.Contains(out.String(), "回读超时，已收到 7 字节") {
			t.Fatalf("输出缺少超时字节数：\n%s", out.String())
		}
	}
}

type fakeTimeoutError struct{}

func (fakeTimeoutError) Error() string   { return "i/o timeout" }
func (fakeTimeoutError) Timeout() bool   { return true }
func (fakeTimeoutError) Temporary() bool { return true }

func TestReadFileCopyResponses(t *testing.T) {
	updates := []session.Update{{FileCopy: []session.FileCopyMessage{{Kind: 104}}}}
	next := func() (session.Update, error) {
		if len(updates) > 0 {
			u := updates[0]
			updates = updates[1:]
			return u, nil
		}
		return session.Update{}, fakeTimeoutError{}
	}
	var out bytes.Buffer
	if err := readFileCopyResponses(next, &out); err != nil {
		t.Fatalf("超时应视为正常：%v", err)
	}
	if !strings.Contains(out.String(), "kind=104（End）") {
		t.Fatalf("输出未打印响应：%s", out.String())
	}

	otherErr := fmt.Errorf("连接断开")
	updates = nil
	if err := readFileCopyResponses(func() (session.Update, error) {
		return session.Update{}, otherErr
	}, &out); err != otherErr {
		t.Fatalf("非超时错误 = %v，期望 %v", err, otherErr)
	}
}

func TestVerifyFileCopyContent(t *testing.T) {
	var out bytes.Buffer
	if err := verifyFileCopyContent([]byte("abc"), []byte("abc"), &out); err != nil {
		t.Fatal(err)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("abc")))
	if !strings.Contains(out.String(), hash) || !strings.Contains(out.String(), fileCopyProbePath) ||
		!strings.Contains(out.String(), "校验通过") {
		t.Fatalf("输出不符：\n%s", out.String())
	}
	out.Reset()
	if err := verifyFileCopyContent([]byte("abc"), []byte("abd"), &out); err == nil ||
		!strings.Contains(err.Error(), "不一致") {
		t.Fatalf("哈希不一致时错误 = %v", err)
	}
	if !strings.Contains(out.String(), "上传 SHA-256") || !strings.Contains(out.String(), "回读 SHA-256") {
		t.Fatalf("输出缺少哈希：\n%s", out.String())
	}
}

func TestPrintFileCopyMessagePayloadHex(t *testing.T) {
	var out bytes.Buffer
	unknown := session.FileCopyMessage{Kind: 200, SID: 2, Arg: 327680, Payload: []byte{0xab}}
	if err := printFileCopyMessage(&out, "收到", unknown); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"kind=200（未知）", "payload 1 字节", "payload 前 1 字节 hex=ab"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("未知消息输出缺少 %q：\n%s", want, out.String())
		}
	}

	out.Reset()
	long := make([]byte, 100)
	for i := range long {
		long[i] = byte(i)
	}
	data := session.FileCopyMessage{Kind: 102, Payload: long}
	if err := printFileCopyMessage(&out, "收到", data); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "payload 100 字节") {
		t.Fatalf("Data 总长度丢失：\n%s", out.String())
	}
	hexPrefix := fmt.Sprintf("payload 前 64 字节 hex=%x\n", long[:64])
	if !strings.Contains(out.String(), hexPrefix) {
		t.Fatalf("Data 输出缺少前 64 字节 hex：\n%s", out.String())
	}
	if strings.Contains(out.String(), fmt.Sprintf("%x", long[64:])) {
		t.Fatalf("Data 不应打印超过 64 字节：\n%s", out.String())
	}

	out.Reset()
	if err := printFileCopyMessage(&out, "收到", session.FileCopyMessage{Kind: 104}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "payload 前") {
		t.Fatalf("空 payload 不应打印 hex：\n%s", out.String())
	}
}

func TestPrintFileCopyReadResult(t *testing.T) {
	text := []byte("ARD probe\n第二行\n")
	var out bytes.Buffer
	if err := printFileCopyReadResult(text, &out); err != nil {
		t.Fatal(err)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(text))
	for _, want := range []string{
		fmt.Sprintf("读回 %d 字节", len(text)), "回读 SHA-256：" + hash,
		fmt.Sprintf("前 %d 字节 UTF-8 文本", len(text)), "ARD probe", "第二行",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("文本输出缺少 %q：\n%s", want, out.String())
		}
	}

	binaryData := []byte{0x00, 0x01, 0xff, 0xfe}
	out.Reset()
	if err := printFileCopyReadResult(binaryData, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "前 4 字节 hex=0001fffe") {
		t.Fatalf("二进制输出缺少 hex 摘要：\n%s", out.String())
	}
	if strings.Contains(out.String(), "UTF-8 文本") {
		t.Fatalf("二进制输出不应标记为文本：\n%s", out.String())
	}

	long := bytes.Repeat([]byte("a"), fileCopyReadTextLimit+10)
	out.Reset()
	if err := printFileCopyReadResult(long, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), fmt.Sprintf("读回 %d 字节", len(long))) ||
		!strings.Contains(out.String(), fmt.Sprintf("前 %d 字节 UTF-8 文本", fileCopyReadTextLimit)) {
		t.Fatalf("长文本应只打印前 %d 字节摘要：\n%s", fileCopyReadTextLimit, out.String())
	}

	out.Reset()
	if err := printFileCopyReadResult(nil, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "读回 0 字节") || strings.Contains(out.String(), "前 0 字节") {
		t.Fatalf("空数据输出不符：\n%s", out.String())
	}
}

func TestCheckFileCopyFlags(t *testing.T) {
	for _, tc := range []struct {
		name                string
		readOnly, probe     bool
		overwrite, mkdir    bool
		timeout             time.Duration
		user, snapshot      string
		pasteboard          time.Duration
		hp, adaptive, click bool
		wantError           string
	}{
		{name: "未启用"},
		{name: "启用", probe: true, timeout: time.Second, user: "me"},
		{name: "只读启用", readOnly: true, timeout: time.Second, user: "me"},
		{name: "缺少用户", probe: true, timeout: time.Second, wantError: "-user"},
		{name: "只读缺少用户", readOnly: true, timeout: time.Second, wantError: "-user"},
		{name: "超时为 0", probe: true, user: "me", wantError: "-filecopy-timeout"},
		{name: "只读超时为 0", readOnly: true, user: "me", wantError: "-filecopy-timeout"},
		{name: "超时为负", probe: true, timeout: -time.Second, user: "me", wantError: "-filecopy-timeout"},
		{name: "只读超时为负", readOnly: true, timeout: -time.Second, user: "me", wantError: "-filecopy-timeout"},
		{name: "与 snapshot 互斥", probe: true, timeout: time.Second, user: "me", snapshot: "a.png", wantError: "不能与"},
		{name: "只读与 snapshot 互斥", readOnly: true, timeout: time.Second, user: "me", snapshot: "a.png", wantError: "不能与"},
		{name: "与 pasteboard 互斥", probe: true, timeout: time.Second, user: "me", pasteboard: time.Second, wantError: "不能与"},
		{name: "只读与 pasteboard 互斥", readOnly: true, timeout: time.Second, user: "me", pasteboard: time.Second, wantError: "不能与"},
		{name: "与 hp 互斥", probe: true, timeout: time.Second, user: "me", hp: true, wantError: "不能与"},
		{name: "只读与 hp 互斥", readOnly: true, timeout: time.Second, user: "me", hp: true, wantError: "不能与"},
		{name: "与 adaptive 互斥", probe: true, timeout: time.Second, user: "me", adaptive: true, wantError: "不能与"},
		{name: "只读与 adaptive 互斥", readOnly: true, timeout: time.Second, user: "me", adaptive: true, wantError: "不能与"},
		{name: "与 click 互斥", probe: true, timeout: time.Second, user: "me", click: true, wantError: "不能与"},
		{name: "只读与 click 互斥", readOnly: true, timeout: time.Second, user: "me", click: true, wantError: "不能与"},
		{name: "只读与 probe 互斥", readOnly: true, probe: true, timeout: time.Second, user: "me", wantError: "-filecopy-probe"},
		{name: "防覆盖启用", overwrite: true, timeout: time.Second, user: "me"},
		{name: "建目录启用", mkdir: true, timeout: time.Second, user: "me"},
		{name: "防覆盖缺少用户", overwrite: true, timeout: time.Second, wantError: "-user"},
		{name: "建目录缺少用户", mkdir: true, timeout: time.Second, wantError: "-user"},
		{name: "防覆盖超时为 0", overwrite: true, user: "me", wantError: "-filecopy-timeout"},
		{name: "建目录超时为负", mkdir: true, timeout: -time.Second, user: "me", wantError: "-filecopy-timeout"},
		{name: "防覆盖与 snapshot 互斥", overwrite: true, timeout: time.Second, user: "me", snapshot: "a.png", wantError: "不能与"},
		{name: "建目录与 pasteboard 互斥", mkdir: true, timeout: time.Second, user: "me", pasteboard: time.Second, wantError: "不能与"},
		{name: "防覆盖与 hp 互斥", overwrite: true, timeout: time.Second, user: "me", hp: true, wantError: "不能与"},
		{name: "建目录与 adaptive 互斥", mkdir: true, timeout: time.Second, user: "me", adaptive: true, wantError: "不能与"},
		{name: "防覆盖与 click 互斥", overwrite: true, timeout: time.Second, user: "me", click: true, wantError: "不能与"},
		{name: "防覆盖与 probe 互斥", overwrite: true, probe: true, timeout: time.Second, user: "me", wantError: "-filecopy-probe"},
		{name: "防覆盖与只读互斥", overwrite: true, readOnly: true, timeout: time.Second, user: "me", wantError: "-filecopy-overwrite"},
		{name: "防覆盖与建目录互斥", overwrite: true, mkdir: true, timeout: time.Second, user: "me", wantError: "-filecopy-mkdir"},
		{name: "建目录与 probe 互斥", mkdir: true, probe: true, timeout: time.Second, user: "me", wantError: "-filecopy-mkdir"},
		{name: "建目录与只读互斥", mkdir: true, readOnly: true, timeout: time.Second, user: "me", wantError: "-filecopy-mkdir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkFileCopyFlags(tc.readOnly, tc.probe, tc.overwrite, tc.mkdir, tc.timeout, tc.user, tc.snapshot, tc.pasteboard, tc.hp, tc.adaptive, tc.click)
			if tc.wantError == "" {
				if err != nil {
					t.Fatalf("错误 %v，期望通过", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("错误 %v，期望包含 %q", err, tc.wantError)
			}
		})
	}
}

func TestFileCopyFixedProbePaths(t *testing.T) {
	if fileCopyOverwriteDir != "/private/tmp" || fileCopyOverwriteName != "ard-0x22-overwrite-probe.txt" ||
		fileCopyOverwritePath != "/private/tmp/ard-0x22-overwrite-probe.txt" ||
		fileCopyOverwritePattern != "/private/tmp/ard-0x22-overwrite-probe*" {
		t.Fatalf("防覆盖固定路径被改动：%s / %s / %s / %s", fileCopyOverwriteDir, fileCopyOverwriteName, fileCopyOverwritePath, fileCopyOverwritePattern)
	}
	if fileCopyOverwritePath == fileCopyProbePath || fileCopyOverwriteName == fileCopyProbeName {
		t.Fatal("防覆盖固定路径与原有探针路径重名")
	}
	if fileCopyMkdirName != "ard-0x22-probe-dir" || fileCopyMkdirPath != "/private/tmp/ard-0x22-probe-dir" ||
		fileCopyMkdirChildName != "child.txt" || fileCopyMkdirChildPath != "/private/tmp/ard-0x22-probe-dir/child.txt" {
		t.Fatalf("建目录固定路径被改动：%s / %s / %s / %s", fileCopyMkdirName, fileCopyMkdirPath, fileCopyMkdirChildName, fileCopyMkdirChildPath)
	}
}

func TestFileCopyOverwriteContent(t *testing.T) {
	now := time.Date(2026, 12, 15, 1, 2, 3, 4, time.UTC)
	a := fileCopyOverwriteContent(1, now)
	b := fileCopyOverwriteContent(2, now)
	if !bytes.Contains(a, []byte("round 1 marker A 2026-12-15T01:02:03.000000004Z")) {
		t.Fatalf("第 1 份内容不符：%q", a)
	}
	if !bytes.Contains(b, []byte("round 2 marker B 2026-12-15T01:02:03.000000004Z")) {
		t.Fatalf("第 2 份内容不符：%q", b)
	}
	if bytes.Equal(a, b) {
		t.Fatal("两次上传内容应不同")
	}
	c := fileCopyMkdirContent("步骤 a", now)
	d := fileCopyMkdirContent("步骤 c", now)
	if !bytes.Contains(c, []byte("步骤 a")) || !bytes.Contains(d, []byte("步骤 c")) || bytes.Equal(c, d) {
		t.Fatalf("建目录两次上传内容应可区分：%q / %q", c, d)
	}
}

func TestFileCopyDirectoryMessages(t *testing.T) {
	msgs := fileCopyDirectoryMessages(fileCopyProbeDir, fileCopyMkdirName)
	if len(msgs) != 3 {
		t.Fatalf("建目录消息条数 = %d，期望 3（无 Data）", len(msgs))
	}
	start, attr, end := msgs[0], msgs[1], msgs[2]
	if start.Kind != fileCopyKindStartFileReceive || attr.Kind != fileCopyKindAttributes || end.Kind != fileCopyKindEnd {
		t.Fatalf("kind 序列不符：%d %d %d", start.Kind, attr.Kind, end.Kind)
	}
	if len(start.Payload) != 4+2+len(fileCopyProbeDir)+1 ||
		binary.BigEndian.Uint32(start.Payload[:4]) != 4 ||
		binary.BigEndian.Uint16(start.Payload[4:6]) != uint16(len(fileCopyProbeDir)) ||
		string(start.Payload[6:len(start.Payload)-1]) != fileCopyProbeDir ||
		start.Payload[len(start.Payload)-1] != 0x00 {
		t.Fatalf("StartFileReceive payload 不符：%x", start.Payload)
	}
	if attr.Sub != 0 || attr.Ver != 1 || attr.SID != 2 || attr.Arg != 0x02000000 ||
		len(attr.Payload) != 100+len(fileCopyMkdirName) {
		t.Fatalf("Attributes 目录头部不符：%+v", attr)
	}
	if binary.BigEndian.Uint32(attr.Payload[42:]) != 0 ||
		binary.BigEndian.Uint16(attr.Payload[0x5a:]) != 0o040755 ||
		binary.BigEndian.Uint16(attr.Payload[0x60:]) != uint16(len(fileCopyMkdirName)) ||
		string(attr.Payload[0x64:]) != fileCopyMkdirName {
		t.Fatalf("Attributes 目录 payload 不符：%x", attr.Payload)
	}
	if end.Sub != 0 || end.Ver != 1 || end.SID != 2 || end.Arg != 0 || len(end.Payload) != 0 {
		t.Fatalf("End 头部不符：%+v", end)
	}

	upload := fileCopyUploadMessages(fileCopyMkdirPath, []byte("abc"), fileCopyMkdirChildName)
	if len(upload) != 5 {
		t.Fatalf("子文件上传消息条数 = %d，期望 5", len(upload))
	}
	upStart := upload[0]
	if len(upStart.Payload) != 4+2+len(fileCopyMkdirPath)+1 ||
		binary.BigEndian.Uint16(upStart.Payload[4:6]) != uint16(len(fileCopyMkdirPath)) ||
		string(upStart.Payload[6:len(upStart.Payload)-1]) != fileCopyMkdirPath ||
		upStart.Payload[len(upStart.Payload)-1] != 0x00 {
		t.Fatalf("子文件 StartFileReceive payload 不符：%x", upStart.Payload)
	}
	upAttr := upload[2]
	if upAttr.Arg != 0x01000000 || binary.BigEndian.Uint16(upAttr.Payload[0x5a:]) != 0o100644 ||
		string(upAttr.Payload[0x64:]) != fileCopyMkdirChildName {
		t.Fatalf("子文件 Attributes 不符：%+v", upAttr)
	}
}

func TestDecodeFileCopyStatus(t *testing.T) {
	const name = "ard-0x22-probe.txt"
	valid := session.FileCopyMessage{
		Kind: 200, Sub: 2, Ver: 1, SID: 2,
		Arg:     uint32(len(name)),
		Payload: append([]byte(name), 0),
	}
	got := decodeFileCopyStatus(valid)
	if got.ErrorCode != 0 || got.NameLength != uint16(len(name)) || got.Name != name || !got.Valid || got.Warning != "" {
		t.Fatalf("有效状态解码不符：%+v", got)
	}
	if got.AcceptedName() != name {
		t.Fatalf("AcceptedName = %q，期望 %q", got.AcceptedName(), name)
	}

	withCode := valid
	withCode.Arg = uint32(7)<<16 | uint32(len(name))
	got = decodeFileCopyStatus(withCode)
	if got.ErrorCode != 7 || got.NameLength != uint16(len(name)) || !got.Valid || got.AcceptedName() != "" {
		t.Fatalf("错误码状态解码不符：%+v", got)
	}

	for _, tc := range []struct {
		name        string
		arg         uint32
		payload     []byte
		wantName    string
		wantValid   bool
		wantWarning string
	}{
		{name: "长度超过 payload", arg: 10, payload: []byte("abc\x00"), wantWarning: "超过 payload 长度"},
		{name: "缺少末尾 NUL", arg: 3, payload: []byte("abc"), wantName: "abc", wantWarning: "缺少末尾 NUL"},
		{name: "末尾不是 NUL", arg: 3, payload: []byte("abcX"), wantName: "abc", wantWarning: "不是 NUL"},
		{name: "NUL 后有多余字节", arg: 3, payload: []byte("abc\x00z"), wantName: "abc", wantWarning: "还有 1 字节"},
		{name: "空名字", arg: 0, payload: []byte{0}, wantName: "", wantValid: true},
		{name: "空 payload", arg: 0, payload: nil, wantWarning: "缺少末尾 NUL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := session.FileCopyMessage{Kind: 200, Arg: tc.arg, Payload: tc.payload}
			s := decodeFileCopyStatus(m)
			if s.Name != tc.wantName || s.Valid != tc.wantValid || !strings.Contains(s.Warning, tc.wantWarning) {
				t.Fatalf("解码 = %+v，期望名字 %q Valid=%v 警告含 %q", s, tc.wantName, tc.wantValid, tc.wantWarning)
			}
			if tc.wantName == "" || !tc.wantValid {
				if s.AcceptedName() != "" {
					t.Fatalf("无效状态不应返回可回读文件名：%+v", s)
				}
			}
		})
	}

	invalidName := session.FileCopyMessage{Kind: 200, Arg: 2, Payload: []byte("..\x00")}
	s := decodeFileCopyStatus(invalidName)
	if !s.Valid || s.Name != ".." || s.AcceptedName() != "" || validFileCopyName(s.Name) {
		t.Fatalf("非法文件名 %q 不应被接受：%+v", s.Name, s)
	}
	for _, name := range []string{"", ".", "..", "a/b", "a\x00b", string([]byte{0xff})} {
		if validFileCopyName(name) {
			t.Fatalf("文件名 %q 应判为无效", name)
		}
	}
	if !validFileCopyName(name) {
		t.Fatalf("文件名 %q 应有效", name)
	}
}

func TestPrintFileCopyStatus(t *testing.T) {
	const name = "ard-0x22-probe.txt"
	m := session.FileCopyMessage{
		Kind: 200, Sub: 2, Ver: 1, SID: 2, Arg: uint32(len(name)) | 3<<16,
		Payload: append([]byte(name), 0),
	}
	var out bytes.Buffer
	if err := printFileCopyStatus(&out, m); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"kind=200 状态解码", "kind=200", "sub=2", "ver=1", "sid=2",
		fmt.Sprintf("arg=%d", m.Arg), "error code=3", "name length=18",
		fmt.Sprintf("文件名（去掉末尾 NUL）：%q", name),
		fmt.Sprintf("payload hex=%x", m.Payload),
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("状态输出缺少 %q：\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "注意：") {
		t.Fatalf("有效状态不应打印警告：\n%s", out.String())
	}

	out.Reset()
	broken := session.FileCopyMessage{Kind: 200, Arg: 50, Payload: []byte{0xab}}
	if err := printFileCopyStatus(&out, broken); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"error code=0", "name length=50", "无法解码", "超过 payload 长度", "payload hex=ab"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("畸形状态输出缺少 %q：\n%s", want, out.String())
		}
	}
}

func TestPrintFileCopyStatusFailure(t *testing.T) {
	status := decodeFileCopyStatus(session.FileCopyMessage{Kind: 200, Arg: 3<<16 | 1, Payload: []byte("a\x00")})
	var out bytes.Buffer
	if err := printFileCopyStatusFailure(&out, "测试", status); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "测试 未成功") || !strings.Contains(out.String(), "error code=3") {
		t.Fatalf("错误码失败输出不符：\n%s", out.String())
	}

	out.Reset()
	empty := decodeFileCopyStatus(session.FileCopyMessage{Kind: 200, Arg: 0, Payload: []byte{0}})
	if err := printFileCopyStatusFailure(&out, "测试", empty); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "文件名为空") {
		t.Fatalf("空名字失败输出不符：\n%s", out.String())
	}

	out.Reset()
	bad := decodeFileCopyStatus(session.FileCopyMessage{Kind: 200, Arg: 50, Payload: []byte{0xab}})
	if err := printFileCopyStatusFailure(&out, "测试", bad); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "状态格式无效") {
		t.Fatalf("格式无效失败输出不符：\n%s", out.String())
	}

	out.Reset()
	dot := decodeFileCopyStatus(session.FileCopyMessage{Kind: 200, Arg: 2, Payload: []byte("..\x00")})
	if err := printFileCopyStatusFailure(&out, "测试", dot); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "文件名无效") {
		t.Fatalf("非法名字失败输出不符：\n%s", out.String())
	}
}

func TestReadFileCopyStatus(t *testing.T) {
	const name = "ard-0x22-overwrite-probe-2.txt"
	status := session.FileCopyMessage{Kind: 200, Sub: 2, Ver: 1, SID: 2, Arg: uint32(len(name)), Payload: append([]byte(name), 0)}
	updates := []session.Update{
		{},
		{FileCopy: []session.FileCopyMessage{{Kind: 101, SID: 2}, {Kind: 100, SID: 2}}},
		{FileCopy: []session.FileCopyMessage{status}},
	}
	next := func() (session.Update, error) {
		if len(updates) == 0 {
			t.Fatal("收到 kind=200 后不应继续读取")
		}
		u := updates[0]
		updates = updates[1:]
		return u, nil
	}
	var out bytes.Buffer
	got, err := readFileCopyStatus(next, &out)
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != 200 || got.Arg != status.Arg || !bytes.Equal(got.Payload, status.Payload) {
		t.Fatalf("返回状态消息不符：%+v", got)
	}
	for _, want := range []string{
		"收到 0x22：kind=101（Attributes）", "收到 0x22：kind=100（Stat）",
		"收到 0x22：kind=200（未知）", "kind=200 状态解码",
		fmt.Sprintf("文件名（去掉末尾 NUL）：%q", name), fmt.Sprintf("payload hex=%x", status.Payload),
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("输出缺少 %q：\n%s", want, out.String())
		}
	}

	out.Reset()
	_, err = readFileCopyStatus(func() (session.Update, error) {
		return session.Update{}, fakeTimeoutError{}
	}, &out)
	if err == nil || !strings.Contains(err.Error(), "超时") || !strings.Contains(err.Error(), "kind=200") {
		t.Fatalf("超时错误 = %v，期望说明等待 kind=200 超时", err)
	}

	otherErr := fmt.Errorf("连接断开")
	if _, err := readFileCopyStatus(func() (session.Update, error) {
		return session.Update{}, otherErr
	}, &out); err != otherErr {
		t.Fatalf("非超时错误 = %v，期望 %v", err, otherErr)
	}
}

func TestPrintFileCopyCompare(t *testing.T) {
	upload := []byte("same")
	var out bytes.Buffer
	same, err := printFileCopyCompare("第 1 次上传文件", upload, []byte("same"), &out)
	if err != nil {
		t.Fatal(err)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(upload))
	if !same || !strings.Contains(out.String(), "读回 4 字节") ||
		!strings.Contains(out.String(), "回读 SHA-256："+hash) ||
		!strings.Contains(out.String(), "第 1 次上传文件：与对应上传内容一致") {
		t.Fatalf("一致输出不符：same=%v\n%s", same, out.String())
	}

	out.Reset()
	same, err = printFileCopyCompare("第 2 次上传文件", upload, []byte("diff"), &out)
	if err != nil {
		t.Fatal(err)
	}
	if same || !strings.Contains(out.String(), "第 2 次上传文件：与对应上传内容不一致") ||
		!strings.Contains(out.String(), "上传 4 字节") || !strings.Contains(out.String(), hash) {
		t.Fatalf("不一致输出不符：same=%v\n%s", same, out.String())
	}
}

func TestPrintFileCopyProbeHints(t *testing.T) {
	var out bytes.Buffer
	if err := printFileCopyOverwriteHint(&out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"探针固定路径：/private/tmp/ard-0x22-overwrite-probe.txt",
		"ls -la /private/tmp/ard-0x22-overwrite-probe*",
		"rm -f /private/tmp/ard-0x22-overwrite-probe*",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("防覆盖提示缺少 %q：\n%s", want, out.String())
		}
	}

	out.Reset()
	if err := printFileCopyMkdirHint(&out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"探针固定目录：/private/tmp/ard-0x22-probe-dir",
		"rm -rf /private/tmp/ard-0x22-probe-dir",
	} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("建目录提示缺少 %q：\n%s", want, out.String())
		}
	}
}

func TestReadFileCopyDownloadForProbeStatus(t *testing.T) {
	const name = "ard-0x22-overwrite-probe.txt"
	rejected := session.FileCopyMessage{
		Kind: 200, Sub: 0, Ver: 1, SID: 2, Arg: 12<<16 | uint32(len(name)),
		Payload: append([]byte(name), 0),
	}
	updates := []session.Update{
		{FileCopy: []session.FileCopyMessage{{Kind: 102, Payload: []byte("part")}, rejected}},
	}
	next := func() (session.Update, error) {
		if len(updates) == 0 {
			t.Fatal("收到拒绝状态后不应继续读取")
		}
		u := updates[0]
		updates = updates[1:]
		return u, nil
	}
	var out bytes.Buffer
	got, err := readFileCopyDownloadForProbe(next, &out)
	if err == nil || !strings.Contains(err.Error(), "拒绝") || !strings.Contains(err.Error(), "error code=12") {
		t.Fatalf("回读拒绝错误 = %v，期望说明 error code=12", err)
	}
	if string(got.Data) != "part" || got.Done {
		t.Fatalf("聚合结果 = %q，Done=%v", got.Data, got.Done)
	}
	for _, want := range []string{"kind=200 状态解码", "error code=12", fmt.Sprintf("文件名（去掉末尾 NUL）：%q", name)} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("回读拒绝输出缺少 %q：\n%s", want, out.String())
		}
	}

	updates = []session.Update{{FileCopy: []session.FileCopyMessage{{Kind: 102, Payload: []byte("ok")}, {Kind: 104}}}}
	got, err = readFileCopyDownloadForProbe(next, &out)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Data) != "ok" || !got.Done {
		t.Fatalf("正常回读结果 = %q，Done=%v", got.Data, got.Done)
	}
}
