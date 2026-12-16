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

// ErrInvalidInput 表示单个输入事件未通过本地校验，连接仍可使用。
var ErrInvalidInput = errors.New("无效的输入事件")

// PointOutsideError 保存校验时的帧缓冲边界，供交互客户端修正排队期间过时的坐标。
type PointOutsideError struct {
	Point  image.Point
	Bounds image.Rectangle
}

func (e *PointOutsideError) Error() string {
	return fmt.Sprintf("坐标 (%d,%d) 不在帧缓冲 %v 内", e.Point.X, e.Point.Y, e.Bounds)
}

func (e *PointOutsideError) Unwrap() error { return ErrInvalidInput }

func (s *Session) checkPoint(x, y int) error {
	bounds := s.Framebuffer().Bounds()
	if !image.Pt(x, y).In(bounds) {
		return &PointOutsideError{Point: image.Pt(x, y), Bounds: bounds}
	}
	return nil
}

// scaledCoord 把缩放后帧缓冲里的坐标除以生效系数，四舍五入并夹到 [0, 65535]。
func scaledCoord(v int, scale float64) uint16 {
	return uint16(min(max(math.Round(float64(v)/scale), 0), 65535))
}

// SendPointer 发送当前按键掩码。x、y 是当前（可能已被服务端缩放的）帧缓冲像素坐标，
// 按当前帧缓冲检查范围；Mac 按缩放前的像素读指针，所以发送前除以生效系数并四舍五入，夹到 [0, 65535]。
// 可从其他 goroutine 调用。
func (s *Session) SendPointer(mask uint8, x, y int) error {
	if mask&^(ButtonLeft|ButtonRight|ButtonMiddle) != 0 {
		return fmt.Errorf("%w：不支持的指针掩码 0x%02x", ErrInvalidInput, mask)
	}
	if err := s.checkPoint(x, y); err != nil {
		return err
	}
	msg := [6]byte{0x05, mask}
	scale := s.scale()
	binary.BigEndian.PutUint16(msg[2:4], scaledCoord(x, scale))
	binary.BigEndian.PutUint16(msg[4:6], scaledCoord(y, scale))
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

// SendScroll 发送滚轮事件；点增量向右、向下为正。x、y 是当前（可能已被服务端缩放的）帧缓冲像素坐标，
// 换算规则与 SendPointer 相同（除以生效系数、四舍五入、夹到 [0, 65535]）。可从其他 goroutine 调用。
func (s *Session) SendScroll(dx, dy, x, y int) error {
	if !s.ServerInit().Accepts(0x17) {
		return fmt.Errorf("%w：服务端不接受滚轮事件 0x17", ErrInvalidInput)
	}
	if err := s.checkPoint(x, y); err != nil {
		return err
	}
	msg := [58]byte{0x17, 0, 0, 54, 0, 1, 0, 11}
	for axis, delta := range [...]int{dx, dy} {
		// 以范围最窄的 16.16 字段为准，先检查再取反、放大。
		if delta < -(math.MaxInt32*10/65536) || delta > -(math.MinInt32*10/65536) {
			return fmt.Errorf("%w：滚轮点增量 %d 超出协议范围", ErrInvalidInput, delta)
		}
		points := -int64(delta)
		binary.BigEndian.PutUint16(msg[8+2*axis:], uint16(points/10))
		binary.BigEndian.PutUint32(msg[14+4*axis:], uint32(points*65536/10))
		binary.BigEndian.PutUint32(msg[26+4*axis:], uint32(points))
	}
	binary.BigEndian.PutUint32(msg[50:54], 2)
	scale := s.scale()
	binary.BigEndian.PutUint16(msg[54:56], scaledCoord(x, scale))
	binary.BigEndian.PutUint16(msg[56:58], scaledCoord(y, scale))
	return s.send(msg[:])
}
