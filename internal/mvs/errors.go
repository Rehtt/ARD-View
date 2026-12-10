package mvs

import (
	"errors"
	"fmt"
)

// 解码出错时帧缓冲保留矩形在失败前画下的内容。

var (
	// ErrNoTables：量化表之前就来了画面。
	ErrNoTables = errors.New("mvs: 量化表之前就来了画面")
	// ErrOverrun：码流读过正文末尾，却还没读完矩形的最后一个瓦片。
	ErrOverrun = errors.New("mvs: 更新读过了正文末尾")
	// ErrCoefficients：瓦片的系数读不出来。
	ErrCoefficients = errors.New("mvs: 瓦片系数无法读取")
	// ErrUnrefinable：部分更新要细化的瓦片，上次完整更新没有用系数编码。
	ErrUnrefinable = errors.New("mvs: 细化了一个完整更新没有编码过的瓦片")
)

// ShortError：正文短得放不下自己的头。
type ShortError struct {
	Kind byte
	Len  int
}

func (e ShortError) Error() string {
	return fmt.Sprintf("mvs: 类型 %d 的正文只有 %d 字节，不够头部", e.Kind, e.Len)
}

// KindError：正文第一个字节不是三种更新之一。
type KindError byte

func (e KindError) Error() string { return fmt.Sprintf("mvs: 正文类型 %d 不是更新", byte(e)) }

// TablesError：量化表消息的长度不是 129 字节。
type TablesError int

func (e TablesError) Error() string {
	return fmt.Sprintf("mvs: 量化表长度 %d 字节，应为 %d", int(e), tablesLen)
}

// BoundsError：矩形放不进帧缓冲。
type BoundsError struct{ X, Y, W, H, Width, Height int }

func (e BoundsError) Error() string {
	return fmt.Sprintf("mvs: 矩形 %dx%d 位于 %d,%d，超出 %dx%d 的帧缓冲", e.W, e.H, e.X, e.Y, e.Width, e.Height)
}

// OffsetError：完整更新的数据流起点超过正文末尾。
type OffsetError struct{ Offset, Len int }

func (e OffsetError) Error() string {
	return fmt.Sprintf("mvs: 数据流起点 %d 超出 %d 字节的正文", e.Offset, e.Len)
}

// MarkError：流在最后一个瓦片之后没有以标记结束。
type MarkError struct{ Want, Got uint32 }

func (e MarkError) Error() string {
	return fmt.Sprintf("mvs: 更新结束于 %#04x，应为 %#04x", e.Got, e.Want)
}
