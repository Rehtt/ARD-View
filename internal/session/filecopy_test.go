package session

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
	"testing"
)

// 0x22 在位图第 4 字节的 0x20 位。
func fileCopyCommands() [16]byte {
	var c [16]byte
	c[4] = 0x20
	return c
}

func fileCopyFrame(sub byte, ver, kind uint16, sid, arg uint32, payload []byte) []byte {
	return cat([]byte{0x22, sub}, u32(uint32(12+len(payload))), u16(int(ver)), u16(int(kind)), u32(sid), u32(arg), payload)
}

func TestFileCopyMarshal(t *testing.T) {
	msg := FileCopyMessage{Sub: 2, Ver: 1, Kind: 102, SID: 0x01020304, Arg: 0xa0b0c0d0, Payload: []byte{1, 2, 3, 4, 5}}
	got := msg.Marshal()
	want := cat(
		[]byte{0x22, 2},
		u32(12+5),
		u16(1),
		u16(102),
		u32(0x01020304),
		u32(0xa0b0c0d0),
		[]byte{1, 2, 3, 4, 5},
	)
	if !bytes.Equal(got, want) {
		t.Fatalf("Marshal = %x\n期望 %x", got, want)
	}
	if binary.BigEndian.Uint32(got[2:6]) != 17 {
		t.Fatalf("L = %d，期望 17", binary.BigEndian.Uint32(got[2:6]))
	}
	if got[0] != 0x22 || got[1] != 2 || binary.BigEndian.Uint16(got[6:8]) != 1 ||
		binary.BigEndian.Uint16(got[8:10]) != 102 || binary.BigEndian.Uint32(got[10:14]) != 0x01020304 ||
		binary.BigEndian.Uint32(got[14:18]) != 0xa0b0c0d0 {
		t.Fatalf("头部偏移不符：%x", got[:18])
	}

	empty := FileCopyMessage{Sub: 1, Ver: 2, Kind: 104, SID: 3, Arg: 4}
	wantEmpty := cat([]byte{0x22, 1}, u32(12), u16(2), u16(104), u32(3), u32(4))
	if got := empty.Marshal(); !bytes.Equal(got, wantEmpty) || len(got) != 18 {
		t.Fatalf("空 payload Marshal = %x，期望 %x", got, wantEmpty)
	}
}

func TestReadFileCopy(t *testing.T) {
	first := FileCopyMessage{Sub: 1, Ver: 1, Kind: 102, SID: 2, Arg: 7, Payload: []byte("hello")}
	second := FileCopyMessage{Sub: 0, Ver: 1, Kind: 104, SID: 2, Arg: 0}
	sess, err := startPairCommands(t, 10, 10, 0, fileCopyCommands(), nil, func(m *fakeMac) {
		m.readN(m.rd, 68)
		m.send(first.Marshal())
		m.send(second.Marshal())
	})
	if err != nil {
		t.Fatal(err)
	}

	u, err := sess.ReadUpdate()
	if err != nil {
		t.Fatal(err)
	}
	if len(u.FileCopy) != 1 || u.FileCopy[0].Sub != first.Sub || u.FileCopy[0].Ver != first.Ver ||
		u.FileCopy[0].Kind != first.Kind || u.FileCopy[0].SID != first.SID || u.FileCopy[0].Arg != first.Arg ||
		!bytes.Equal(u.FileCopy[0].Payload, first.Payload) {
		t.Fatalf("第一条 0x22 解析不符：%+v", u.FileCopy)
	}

	u, err = sess.ReadUpdate()
	if err != nil {
		t.Fatal(err)
	}
	if len(u.FileCopy) != 1 || u.FileCopy[0].Kind != 104 || len(u.FileCopy[0].Payload) != 0 {
		t.Fatalf("第二条 0x22 解析不符：%+v", u.FileCopy)
	}
}

func TestReadFileCopyErrors(t *testing.T) {
	cases := []struct {
		name      string
		msg       []byte
		closeConn bool
		want      string
	}{
		{"长度小于 12", cat([]byte{0x22, 0}, u32(11)), false, "小于 12"},
		{"超过上限", cat([]byte{0x22, 0}, u32(maxFileCopyBody+1)), false, "超过上限"},
		{"正文截断", cat([]byte{0x22, 0}, u32(20), []byte{1, 2, 3}), true, "读取 0x22 正文"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess, err := startPairCommands(t, 10, 10, 0, fileCopyCommands(), nil, func(m *fakeMac) {
				m.readN(m.rd, 68)
				m.send(tc.msg)
				if tc.closeConn {
					_ = m.conn.Close()
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = sess.ReadUpdate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误 %v，期望包含 %q", err, tc.want)
			}
		})
	}
}

func TestSendFileCopy(t *testing.T) {
	msg := FileCopyMessage{Sub: 2, Ver: 1, Kind: 1, SID: 2, Arg: 1, Payload: []byte("路径")}
	expected := fileCopyFrame(msg.Sub, msg.Ver, msg.Kind, msg.SID, msg.Arg, msg.Payload)
	sess, err := startPairCommands(t, 10, 10, 0, fileCopyCommands(), nil, func(m *fakeMac) {
		m.readN(m.rd, 68)
		m.expect(m.rd, "0x22", expected)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.SendFileCopy(msg); err != nil {
		t.Fatal(err)
	}
}

func TestSendFileCopyRejected(t *testing.T) {
	var commands [16]byte
	sess, err := startPairCommands(t, 10, 10, 0, commands, nil, func(m *fakeMac) {
		m.readN(m.rd, 68)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.SendFileCopy(FileCopyMessage{}); err == nil || !strings.Contains(err.Error(), "0x22") {
		t.Fatalf("错误 %v，期望提到 0x22", err)
	}
}

func TestFileCopyStartConstructors(t *testing.T) {
	send, err := NewFileCopyStartFileSend("/Users/alice/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	wantSend := cat([]byte{0, 0, 0, 4, 0, 18}, []byte("/Users/alice/a.txt"))
	if send.Sub != 2 || send.Ver != 1 || send.Kind != FileCopyKindStartFileSend ||
		send.SID != FileCopySID || send.Arg != 1 || !bytes.Equal(send.Payload, wantSend) {
		t.Fatalf("StartFileSend = %+v，payload=%x", send, send.Payload)
	}
	if bytes.HasSuffix(send.Payload, []byte{0}) {
		t.Fatal("StartFileSend 路径末尾不应有 NUL")
	}

	recv, err := NewFileCopyStartFileReceive("/Users/alice/Downloads")
	if err != nil {
		t.Fatal(err)
	}
	if recv.Kind != FileCopyKindStartFileReceive || recv.Sub != 2 || recv.Ver != 1 ||
		recv.SID != FileCopySID || recv.Arg != 1 {
		t.Fatalf("StartFileReceive = %+v", recv)
	}
	if len(recv.Payload) != 6+len("/Users/alice/Downloads")+1 {
		t.Fatalf("StartFileReceive payload 长度 = %d", len(recv.Payload))
	}
	// 长度字段不含末尾 NUL。
	if got := binary.BigEndian.Uint16(recv.Payload[4:6]); got != uint16(len("/Users/alice/Downloads")) {
		t.Fatalf("目录长度字段 = %d", got)
	}
	if recv.Payload[len(recv.Payload)-1] != 0 {
		t.Fatal("StartFileReceive 目录末尾应有 NUL")
	}
}

func TestFileCopyDataConstructors(t *testing.T) {
	stat, err := NewFileCopyStat(0x01020304)
	if err != nil {
		t.Fatal(err)
	}
	if stat.Kind != FileCopyKindStat || stat.Sub != 0 || stat.Ver != 1 || stat.SID != FileCopySID || stat.Arg != 1 || len(stat.Payload) != 48 {
		t.Fatalf("Stat = %+v", stat)
	}
	if binary.BigEndian.Uint32(stat.Payload[8:]) != 0x01020304 ||
		binary.BigEndian.Uint32(stat.Payload[16:]) != 0x01020304 ||
		binary.BigEndian.Uint32(stat.Payload[24:]) != 1 {
		t.Fatalf("Stat payload 字段不符：%x", stat.Payload)
	}

	attr, err := NewFileCopyAttributes("测试.txt", 1234)
	if err != nil {
		t.Fatal(err)
	}
	name := "测试.txt"
	if attr.Kind != FileCopyKindAttributes || attr.Sub != 0 || attr.Ver != 1 || attr.SID != FileCopySID || attr.Arg != 0x01000000 {
		t.Fatalf("Attributes = %+v", attr)
	}
	if len(attr.Payload) != 100+len(name) {
		t.Fatalf("Attributes payload 长度 = %d", len(attr.Payload))
	}
	if got := binary.BigEndian.Uint32(attr.Payload[42:]); got != 1234 {
		t.Fatalf("offset 42 size = %d", got)
	}
	if got := binary.BigEndian.Uint16(attr.Payload[0x5a:]); got != 0o100644 {
		t.Fatalf("mode = %o", got)
	}
	if got := binary.BigEndian.Uint16(attr.Payload[0x60:]); got != uint16(len(name)) {
		t.Fatalf("name 长度 = %d", got)
	}
	if got := string(attr.Payload[0x64:]); got != name {
		t.Fatalf("name = %q", got)
	}

	data, err := NewFileCopyData([]byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if data.Kind != FileCopyKindData || data.Sub != 0 || data.Ver != 1 || data.SID != FileCopySID || data.Arg != 5 || string(data.Payload) != "hello" {
		t.Fatalf("Data = %+v", data)
	}
	// 构造后修改原切片不影响消息 payload。
	src := []byte("abc")
	copied, err := NewFileCopyData(src)
	if err != nil {
		t.Fatal(err)
	}
	src[0] = 'x'
	if string(copied.Payload) != "abc" {
		t.Fatalf("Data payload 应复制原切片：%q", copied.Payload)
	}

	end := NewFileCopyEnd()
	if end.Kind != FileCopyKindEnd || end.Sub != 0 || end.Ver != 1 || end.SID != FileCopySID || end.Arg != 0 || len(end.Payload) != 0 {
		t.Fatalf("End = %+v", end)
	}
}

func TestFileCopyConstructorValidation(t *testing.T) {
	tooLongPath := strings.Repeat("a", 65536)
	for _, path := range []string{"", "a\x00b", "\xff", tooLongPath} {
		if _, err := NewFileCopyStartFileSend(path); err == nil {
			t.Errorf("StartFileSend(%q) 应失败", path)
		}
		if _, err := NewFileCopyStartFileReceive(path); err == nil {
			t.Errorf("StartFileReceive(%q) 应失败", path)
		}
	}
	if _, err := NewFileCopyStartFileSend(strings.Repeat("a", 65535)); err != nil {
		t.Errorf("65535 字节路径应允许：%v", err)
	}
	if _, err := NewFileCopyStartFileSend("\xff"); err == nil {
		t.Fatal("非 UTF-8 路径应失败")
	}

	for _, name := range []string{"", ".", "..", "a/b", "a\x00b", "\xff", strings.Repeat("a", 65536)} {
		if _, err := NewFileCopyAttributes(name, 0); err == nil {
			t.Errorf("Attributes(%q) 应失败", name)
		}
	}
	if _, err := NewFileCopyAttributes("a.txt", -1); err == nil {
		t.Error("负数 size 应失败")
	}
	if _, err := NewFileCopyAttributes("a.txt", math.MaxUint32+1); err == nil {
		t.Error("超过 uint32 的 size 应失败")
	}
	if _, err := NewFileCopyStat(math.MaxUint32 + 1); err == nil {
		t.Error("超过 uint32 的 Stat size 应失败")
	}
	if _, err := NewFileCopyData(make([]byte, FileCopyChunkSize+1)); err == nil {
		t.Error("超过块上限的 Data 应失败")
	}
	if _, err := NewFileCopyData(make([]byte, FileCopyChunkSize)); err != nil {
		t.Errorf("块上限 Data 应允许：%v", err)
	}
}

func TestParseFileCopyStatus(t *testing.T) {
	makeMsg := func(code uint16, name string, extra []byte) FileCopyMessage {
		payload := append([]byte(name), 0)
		payload = append(payload, extra...)
		return FileCopyMessage{
			Kind:    FileCopyKindStatus,
			Arg:     uint32(code)<<16 | uint32(len(name)),
			Payload: payload,
		}
	}
	s := ParseFileCopyStatus(makeMsg(0, "renamed.txt", nil))
	if got, ok := s.SavedName(); !ok || got != "renamed.txt" || s.ErrorCode != 0 || s.NameLength != 11 || !s.Valid {
		t.Fatalf("状态解码 = %+v，名字=%q %v", s, got, ok)
	}
	if got, ok := ParseFileCopyStatus(makeMsg(7, "a.txt", nil)).SavedName(); ok || got != "" {
		t.Fatalf("errorCode 非 0 不应接受：%q %v", got, ok)
	}
	if got, ok := ParseFileCopyStatus(makeMsg(0, "a/b", nil)).SavedName(); ok || got != "" {
		t.Fatalf("含 / 的文件名不应接受：%q %v", got, ok)
	}

	// 长度超过 payload。
	tooLong := FileCopyMessage{Kind: FileCopyKindStatus, Arg: 5, Payload: []byte("ab\x00")}
	if s := ParseFileCopyStatus(tooLong); s.Valid || s.Warning == "" {
		t.Fatalf("长度越界应无效：%+v", s)
	}
	// 缺少末尾 NUL。
	noNul := FileCopyMessage{Kind: FileCopyKindStatus, Arg: 2, Payload: []byte("ab")}
	if s := ParseFileCopyStatus(noNul); s.Valid || !strings.Contains(s.Warning, "NUL") {
		t.Fatalf("缺少 NUL 应无效：%+v", s)
	}
	// 末尾不是 NUL。
	badNul := FileCopyMessage{Kind: FileCopyKindStatus, Arg: 2, Payload: []byte{'a', 'b', 'x'}}
	if s := ParseFileCopyStatus(badNul); s.Valid || !strings.Contains(s.Warning, "不是 NUL") {
		t.Fatalf("末尾非 NUL 应无效：%+v", s)
	}
	// 末尾 NUL 后有多余字节。
	extra := FileCopyMessage{Kind: FileCopyKindStatus, Arg: 2, Payload: []byte{'a', 'b', 0, 1}}
	if s := ParseFileCopyStatus(extra); s.Valid || !strings.Contains(s.Warning, "还有") {
		t.Fatalf("多余字节应无效：%+v", s)
	}
}

func TestParseFileCopyStat(t *testing.T) {
	stat, err := NewFileCopyStat(42)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := ParseFileCopyStat(stat); err != nil || got != 42 {
		t.Fatalf("ParseFileCopyStat = %d, %v", got, err)
	}
	if _, err := ParseFileCopyStat(FileCopyMessage{Payload: make([]byte, 11)}); err == nil {
		t.Fatal("payload 不足 12 字节应失败")
	}
	shortPayload := FileCopyMessage{Payload: make([]byte, 12)}
	binary.BigEndian.PutUint32(shortPayload.Payload[8:], 99)
	if got, err := ParseFileCopyStat(shortPayload); err != nil || got != 99 {
		t.Fatalf("12 字节 payload 应允许：%d, %v", got, err)
	}
}
