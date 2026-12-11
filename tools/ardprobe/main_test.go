package main

import (
	"errors"
	"image"
	"image/color"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Rehtt/ard-view/internal/session"
)

func TestClickUpdateWindow(t *testing.T) {
	type event struct {
		at   time.Duration
		kind byte
	}
	const second = time.Second
	for _, tc := range []struct {
		name    string
		events  []event
		overall time.Duration
		want    time.Duration
	}{
		{"静默", nil, 9 * second, 8 * second},
		{"非像素更新不启动计时，后续像素不延长计时", []event{{second, 0}, {2 * second, 1}, {3 * second, 1}}, 9 * second, 4 * second},
		{"像素来得晚", []event{{7 * second, 1}}, 9 * second, 8 * second},
		{"整体超时优先", nil, second, second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client, server := net.Pipe()
				defer func() { _ = client.Close(); _ = server.Close() }()
				start := time.Now()
				go func() {
					for _, update := range tc.events {
						time.Sleep(time.Until(start.Add(update.at)))
						if _, err := server.Write([]byte{update.kind}); err != nil {
							t.Error(err)
							return
						}
					}
				}()
				read := func() (session.Update, error) {
					var msg [1]byte
					_, err := client.Read(msg[:])
					if msg[0] == 1 {
						return session.Update{Rects: []image.Rectangle{image.Rect(0, 0, 1, 1)}}, err
					}
					return session.Update{Bell: true}, err
				}
				_, err := readClickUpdates(read, client, start.Add(tc.overall), &diagnostics{out: io.Discard})
				if tc.want == tc.overall {
					if !errors.Is(err, os.ErrDeadlineExceeded) {
						t.Fatalf("期望整体超时，得到 %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				if elapsed := time.Since(start); elapsed != tc.want {
					t.Fatalf("等待 %v，期望 %v", elapsed, tc.want)
				}
			})
		})
	}
}

func TestChangedPixels(t *testing.T) {
	before := image.NewRGBA(image.Rect(0, 0, 6, 4))
	after := image.NewRGBA(before.Bounds())
	if count, area := changedPixels(before, after); count != 0 || !area.Empty() {
		t.Fatalf("相同画面：%d 个变化像素，区域 %v", count, area)
	}
	after.SetRGBA(1, 3, color.RGBA{G: 255, A: 255})
	after.SetRGBA(5, 1, color.RGBA{R: 255, A: 255})
	if count, area := changedPixels(before, after); count != 2 || area != image.Rect(1, 1, 6, 4) {
		t.Fatalf("两个不相邻的变化像素：%d 个，区域 %v", count, area)
	}
}

func TestMiscStatusName(t *testing.T) {
	for command, want := range map[uint16]string{
		1: "Mac 用户结束会话", 2: "Mac 剪贴板变化", 3: "Mac 需要承诺的剪贴板数据",
		4: "心跳", 5: "显示器休眠", 6: "显示器唤醒", 9: "允许控制", 10: "只允许观察",
		11: "指针隐藏", 12: "指针显示", 13: "忙碌光标通知 1", 14: "忙碌光标通知 2",
		17: "用户会话变化", 7: "未知", 0xffff: "未知",
	} {
		if got := miscStatusName(command); got != want {
			t.Errorf("命令 %d：%q，期望 %q", command, got, want)
		}
	}
}

func TestLayoutFlagsDescription(t *testing.T) {
	for flags, want := range map[uint32]string{
		0: "", 0x80000000: "", 0x04: "（控制台）", 0x8000000c: "（控制台、登录窗口的锁屏）",
		0x13: "（虚拟显示器、可在虚拟和物理显示器之间切换、登录窗口）",
	} {
		if got := layoutFlagsDescription(flags); got != want {
			t.Errorf("flags %#x：%q，期望 %q", flags, got, want)
		}
	}
}

func TestClickCursorReport(t *testing.T) {
	pos := image.Pt(10, 20)
	for _, after := range []*image.Point{nil, &pos} {
		var output strings.Builder
		diag := &diagnostics{out: &output}
		if err := diag.printUpdate(session.Update{CursorPos: &pos, MiscStatus: []uint16{4}}); err != nil {
			t.Fatal(err)
		}
		client, server := net.Pipe()
		update := &session.Update{CursorPos: after, MiscStatus: []uint16{4, 10}}
		read := func() (session.Update, error) {
			if update == nil {
				return session.Update{}, os.ErrDeadlineExceeded
			}
			next := *update
			update = nil
			return next, nil
		}
		got, err := readClickUpdates(read, client, time.Now().Add(time.Minute), diag)
		_ = client.Close()
		_ = server.Close()
		if err != nil || (got == nil) != (after == nil) || (got != nil && *got != *after) {
			t.Fatalf("点击后位置：%v，期望 %v，错误：%v", got, after, err)
		}
		want := "MiscStatus 4（心跳）\n光标位置 (10,20)\nMiscStatus 10（只允许观察）\n"
		if output.String() != want || diag.heartbeats != 2 {
			t.Fatalf("诊断输出：%q，心跳 %d 次", output.String(), diag.heartbeats)
		}
	}
}

func TestCountReader(t *testing.T) {
	client, server := net.Pipe()
	defer func() { _ = client.Close() }()
	defer func() { _ = server.Close() }()
	go func() {
		_, _ = server.Write([]byte("hello"))
		_, _ = server.Write([]byte("world!"))
	}()
	rd := &countReader{Conn: client}
	buf := make([]byte, 16)
	for i := 0; i < 2; i++ {
		if _, err := rd.Read(buf); err != nil {
			t.Fatal(err)
		}
	}
	if got := rd.n.Load(); got != 11 {
		t.Fatalf("计数 = %d，期望 11", got)
	}
}
