package main

import (
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"github.com/Rehtt/ard-view/internal/hpmedia"
)

// checkDump 校验 -hp-dump 相关选项。
func checkDump(hp bool, path, codec string, frames int) error {
	if path == "" {
		return nil
	}
	switch {
	case !hp:
		return errors.New("-hp-dump 需要 -hp")
	case codec != "h264" && codec != "hevc":
		return errors.New("-hp-codec 只能是 hevc 或 h264")
	case frames <= 0:
		return errors.New("-hp-frames 必须大于零")
	}
	return nil
}

// depacketizer 是 hpmedia.H264Depacketizer 和 hpmedia.HEVCDepacketizer 共有的接口。
type depacketizer interface {
	Push(h hpmedia.RTPHeader, payload []byte) (hpmedia.AccessUnit, bool)
}

// videoDump 把视频包拼成访问单元并以 Annex B 写入 w。只在视频接收 goroutine 里使用，
// 汇总字段在该 goroutine 退出后读取。
type videoDump struct {
	w        io.Writer
	out      io.Writer // 首帧提示
	name     string    // 汇总行里的编码名
	depack   depacketizer
	isSPS    func(nal []byte) bool                              // 按编码判断 NAL 是不是 SPS
	size     func(sps []byte) (w, h int, codec string, ok bool) // 从 SPS 读画面尺寸和 codec 字符串
	limit    int
	offerAt  *atomic.Int64
	wantKey  *atomic.Bool // 通知发送循环尽快发 PLI
	done     func()       // 写满或出错时调用
	frames   int
	lost     int
	written  int64
	writeErr error
}

// newVideoDump 按编码选拆包器和 SPS 读取函数；其余字段由调用方填。
func newVideoDump(codec hpmedia.Codec) *videoDump {
	if codec == hpmedia.HEVC {
		return &videoDump{
			name:   "HEVC",
			depack: hpmedia.NewHEVCDepacketizer(),
			isSPS:  func(nal []byte) bool { return len(nal) >= 2 && nal[0]>>1&0x3f == 33 },
			size:   hpmedia.HEVCSize,
		}
	}
	return &videoDump{
		name:   "H.264",
		depack: hpmedia.NewH264Depacketizer(),
		isSPS:  func(nal []byte) bool { return nal[0]&0x1f == 7 },
		size:   hpmedia.H264Size,
	}
}

// packet 处理一个认证成功的视频 RTP 包。
func (d *videoDump) packet(h hpmedia.RTPHeader, payload []byte) {
	if d.writeErr != nil || d.frames >= d.limit {
		return
	}
	unit, lost := d.depack.Push(h, payload)
	if lost {
		d.lost++
		d.wantKey.Store(true)
		return
	}
	if unit == nil {
		return
	}
	data := hpmedia.AnnexB(unit)
	n, err := d.w.Write(data)
	d.written += int64(n)
	if err != nil {
		d.writeErr = err
		d.done()
		return
	}
	d.frames++
	if d.frames == 1 {
		d.announce(unit, len(data))
	}
	if d.frames >= d.limit {
		d.done()
	}
}

func (d *videoDump) announce(unit hpmedia.AccessUnit, size int) {
	var elapsed time.Duration
	if at := d.offerAt.Load(); at != 0 {
		elapsed = time.Since(time.Unix(0, at)).Round(time.Millisecond)
	}
	for _, nal := range unit {
		if !d.isSPS(nal) {
			continue
		}
		if w, h, codec, ok := d.size(nal); ok {
			_, _ = fmt.Fprintf(d.out, "首帧：%d×%d，编码 %s，%d 字节，距 offer %v\n", w, h, codec, size, elapsed)
			return
		}
	}
	_, _ = fmt.Fprintf(d.out, "首帧：未读到 SPS，%d 字节，距 offer %v\n", size, elapsed)
}
