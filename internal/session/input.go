package session

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
)

const (
	ButtonLeft   = 0x01
	ButtonRight  = 0x02 // Apple 的右键和中键位与标准 RFB 相反。
	ButtonMiddle = 0x04
)

func (s *Session) checkPoint(x, y int) error {
	bounds := s.Framebuffer().Bounds()
	if !image.Pt(x, y).In(bounds) {
		return fmt.Errorf("坐标 (%d,%d) 不在帧缓冲 %v 内", x, y, bounds)
	}
	return nil
}

// SendPointer 在帧缓冲像素坐标发送当前按键掩码。可从其他 goroutine 调用。
func (s *Session) SendPointer(mask uint8, x, y int) error {
	if mask&^(ButtonLeft|ButtonRight|ButtonMiddle) != 0 {
		return fmt.Errorf("不支持的指针掩码 0x%02x", mask)
	}
	if err := s.checkPoint(x, y); err != nil {
		return err
	}
	msg := [6]byte{0x05, mask}
	binary.BigEndian.PutUint16(msg[2:4], uint16(x))
	binary.BigEndian.PutUint16(msg[4:6], uint16(y))
	return s.send(msg[:])
}

// SendKey 发送 X11 keysym 的按下或抬起事件。可从其他 goroutine 调用。
func (s *Session) SendKey(keysym uint32, down bool) error {
	msg := [8]byte{0x04}
	if down {
		msg[1] = 1
	}
	binary.BigEndian.PutUint32(msg[4:8], keysym)
	return s.send(msg[:])
}

// SendScroll 在帧缓冲像素坐标发送滚轮事件；点增量向右、向下为正。可从其他 goroutine 调用。
func (s *Session) SendScroll(dx, dy, x, y int) error {
	if !s.ServerInit().Accepts(0x17) {
		return errors.New("服务端不接受滚轮事件 0x17")
	}
	if err := s.checkPoint(x, y); err != nil {
		return err
	}
	msg := [58]byte{0x17, 0, 0, 54, 0, 1, 0, 11}
	for axis, delta := range [...]int{dx, dy} {
		// 以范围最窄的 16.16 字段为准，先检查再取反、放大。
		if delta < -(math.MaxInt32*10/65536) || delta > -(math.MinInt32*10/65536) {
			return fmt.Errorf("滚轮点增量 %d 超出协议范围", delta)
		}
		points := -int64(delta)
		binary.BigEndian.PutUint16(msg[8+2*axis:], uint16(points/10))
		binary.BigEndian.PutUint32(msg[14+4*axis:], uint32(points*65536/10))
		binary.BigEndian.PutUint32(msg[26+4*axis:], uint32(points))
	}
	binary.BigEndian.PutUint32(msg[50:54], 2)
	binary.BigEndian.PutUint16(msg[54:56], uint16(x))
	binary.BigEndian.PutUint16(msg[56:58], uint16(y))
	return s.send(msg[:])
}
