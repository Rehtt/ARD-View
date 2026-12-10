package main

import (
	"errors"
	"image"
	"image/color"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rehtt/ard/internal/session"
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
				err := readClickUpdates(read, client, start.Add(tc.overall))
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
