package hpmedia

// 本文件移植自 zDesk（https://github.com/andrewtheguy/zdesk）的
// src/vnc_apple.rs，提交 cc4ef5ea21d260957164be9f0ce83790fd3b357e，
// MIT 许可，见同目录 LICENSE-zdesk。

import (
	"encoding/binary"
	"math"
)

const (
	modeEntry      = 0x1c // 模式表每项的字节数
	descriptorHead = 0x9c // 显示器描述符里模式表之前的字节数
	configHead     = 0x0c // 第一个描述符之前的字节数
	displayHz      = 30   // 虚拟显示器刷新率，决定流的帧率上限
	displayName    = "Screen Sharing Virtual Display"
)

// mmPerPixel 是后备像素对应的物理毫米：最大模式按 264 dpi。
const mmPerPixel = 25.4 / 264.0

// 开场模式：3840×2160 像素 / 1920×1080 点，与原生屏幕共享创建虚拟显示器时一致。
const (
	OpeningPixelW, OpeningPixelH = 3840, 2160
	OpeningPointW, OpeningPointH = 1920, 1080
)

// OpeningMode 是开场配置使用的模式（像素宽高、点宽高）。
var OpeningMode = [4]uint16{OpeningPixelW, OpeningPixelH, OpeningPointW, OpeningPointH}

// DisplayConfiguration 生成 SetDisplayConfiguration（0x1d），一个虚拟显示器。
// pixelW×pixelH 为后备像素，pointW×pointH 为逻辑尺寸（2x 时像素为点的两倍）；dynamic 为假用于开场配置（display_flags=0、display_type=0），
// 为真用于会话中途的动态分辨率请求（display_flags=1、display_type=4）。
//
// 描述符：+0x00 u16 描述符长度，+0x02 名字（120 字节，补零），+0x7a u32 display_flags（位 0 动态分辨率），
// +0x7e u32 display_type，+0x82/+0x86 f32 物理毫米，+0x8a/+0x8e u32 最大尺寸，+0x92/+0x94 u16 当前/首选模式，
// +0x96 u32 rotations，+0x9a u16 模式数，之后每个模式 0x1c 字节（四个 u32 尺寸、f64 刷新率、u32 flags）。
func DisplayConfiguration(pixelW, pixelH, pointW, pointH uint16, dynamic bool) []byte {
	modes := [5][4]uint16{
		{pixelW, pixelH, pointW, pointH},
		{2880, 1800, 1440, 900},
		{3840, 2160, 1920, 1080},
		{2880, 1620, 1440, 810},
		{2624, 1696, 1312, 848},
	}
	var maxW, maxH uint16
	for _, m := range modes {
		maxW, maxH = max(maxW, m[0]), max(maxH, m[1])
	}
	descriptor := descriptorHead + len(modes)*modeEntry
	be := binary.BigEndian

	d := make([]byte, 0, descriptor)
	d = be.AppendUint16(d, uint16(descriptor))
	d = append(d, displayName...)
	d = append(d, make([]byte, 0x7a-len(d))...)
	var flags uint32
	if dynamic {
		flags = 1
	}
	d = be.AppendUint32(d, flags)
	var displayType uint32 // 开场配置为 0；动态描述符为 4
	if dynamic {
		displayType = 4
	}
	d = be.AppendUint32(d, displayType)
	mm := func(px uint16) uint32 { return math.Float32bits(float32(float64(px) * mmPerPixel)) }
	d = be.AppendUint32(d, mm(maxW))
	d = be.AppendUint32(d, mm(maxH))
	d = be.AppendUint32(d, uint32(maxW))
	d = be.AppendUint32(d, uint32(maxH))
	d = be.AppendUint16(d, 0) // current_mode_index
	d = be.AppendUint16(d, 0) // preferred_mode_index
	d = be.AppendUint32(d, 7) // rotations，与原生动态描述符一致
	d = be.AppendUint16(d, uint16(len(modes)))
	for _, m := range modes {
		for _, v := range m {
			d = be.AppendUint32(d, uint32(v))
		}
		d = be.AppendUint64(d, math.Float64bits(displayHz))
		d = be.AppendUint32(d, 0) // 模式 flags
	}

	body := make([]byte, 0, configHead-4+len(d))
	body = be.AppendUint16(body, 1) // version
	body = be.AppendUint16(body, 1) // display_count
	body = be.AppendUint32(body, 0) // flags
	body = append(body, d...)
	msg := make([]byte, 0, 4+len(body))
	msg = append(msg, 0x1d, 0)
	msg = be.AppendUint16(msg, uint16(len(body)))
	return append(msg, body...)
}
