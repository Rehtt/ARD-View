package session

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"errors"
	"image"
	"io"
	"math"
	"testing"

	"github.com/Rehtt/ard-view/internal/record"
)

func TestInputMessages(t *testing.T) {
	const x, y = 0x123, 0x234
	var wire bytes.Buffer
	sess := &Session{fb: image.NewRGBA(image.Rect(0, 0, x+1, y+1)), w: record.NewWriter(&wire, testKey, testIV)}
	sess.info.Commands[2] = 0x01
	reader := record.NewReader(&wire, testKey, testIV)
	for _, tc := range []struct {
		name string
		send func() error
		want string
	}{
		{"左键", func() error { return sess.SendPointer(ButtonLeft, x, y) }, "050101230234"},
		{"右键", func() error { return sess.SendPointer(ButtonRight, x, y) }, "050201230234"},
		{"中键", func() error { return sess.SendPointer(ButtonMiddle, x, y) }, "050401230234"},
		{"按键按下", func() error { return sess.SendKey(0x01020304, true) }, "0401000001020304"},
		{"按键抬起", func() error { return sess.SendKey(0x01020304, false) }, "0400000001020304"},
		{"向下四十点", func() error { return sess.SendScroll(0, 40, x, y) },
			"170000360001000b" + "0000fffc0000" + "00000000fffc000000000000" +
				"00000000ffffffd800000000" + "00000000000000000000000000000002" + "01230234"},
		{"向左二十五点", func() error { return sess.SendScroll(-25, 0, x, y) },
			"170000360001000b" + "000200000000" + "000280000000000000000000" +
				"000000190000000000000000" + "00000000000000000000000000000002" + "01230234"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want, err := hex.DecodeString(tc.want)
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.send(); err != nil {
				t.Fatal(err)
			}
			var msg [128]byte
			size, err := reader.Read(msg[:])
			if err != nil || !bytes.Equal(msg[:size], want) || wire.Len() != 0 {
				t.Fatalf("得到 %x，期望 %x，剩余记录字节 %d，错误 %v", msg[:size], want, wire.Len(), err)
			}
		})
	}
}

func TestInputRejectsWithoutWriting(t *testing.T) {
	var wire bytes.Buffer
	sess := &Session{fb: image.NewRGBA(image.Rect(0, 0, 8, 6)), w: record.NewWriter(&wire, testKey, testIV)}
	if err := sess.SendScroll(0, 10, 0, 0); !errors.Is(err, ErrInvalidInput) || wire.Len() != 0 {
		t.Fatalf("未声明滚轮支持：错误 %v，已写 %d 字节", err, wire.Len())
	}
	sess.info.Commands[2] = 0x01
	for _, tc := range []struct {
		name string
		send func() error
	}{
		{"指针右边界", func() error { return sess.SendPointer(0, 8, 0) }},
		{"指针负坐标", func() error { return sess.SendPointer(0, 0, -1) }},
		{"滚轮右边界", func() error { return sess.SendScroll(0, 10, 8, 0) }},
		{"滚轮负坐标", func() error { return sess.SendScroll(0, 10, 0, -1) }},
		{"标准滚轮掩码", func() error { return sess.SendPointer(0x18, 0, 0) }},
		{"增量过大", func() error { return sess.SendScroll(math.MaxInt, 0, 0, 0) }},
		{"增量过小", func() error { return sess.SendScroll(0, math.MinInt, 0, 0) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.send(); !errors.Is(err, ErrInvalidInput) || wire.Len() != 0 {
				t.Fatalf("错误 %v，已写 %d 字节", err, wire.Len())
			}
		})
	}
}

func TestSendPointerDuringReadUpdateResize(t *testing.T) {
	const rounds = 500
	var stream bytes.Buffer
	for index := range rounds {
		stream.Write(fbUpdate(1, rectHdr(0, 0, 3-index%2, 2, -223)))
	}
	sess := &Session{br: bufio.NewReader(&stream), w: record.NewWriter(io.Discard, testKey, testIV), fb: image.NewRGBA(image.Rect(0, 0, 2, 2))}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range rounds {
			update, err := sess.ReadUpdate()
			if err != nil || !update.Resized {
				t.Errorf("未成功调整帧缓冲：%v", err)
				return
			}
		}
	}()
	for range rounds {
		if err := sess.SendPointer(ButtonLeft, 1, 1); err != nil {
			t.Error(err)
			break
		}
	}
	<-done
	err := sess.SendPointer(0, 2, 1)
	outside, ok := errors.AsType[*PointOutsideError](err)
	if !ok || outside.Bounds != image.Rect(0, 0, 2, 2) {
		t.Fatalf("缩回两像素宽后应返回新的坐标范围，得到 %v", err)
	}
}
