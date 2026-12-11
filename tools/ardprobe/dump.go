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
	case codec != "h264":
		return errors.New("-hp-dump 只支持 -hp-codec h264")
	case frames <= 0:
		return errors.New("-hp-frames 必须大于零")
	}
	return nil
}

// h264Dump 把视频包拼成访问单元并以 Annex B 写入 w。只在视频接收 goroutine 里使用，
// 汇总字段在该 goroutine 退出后读取。
type h264Dump struct {
	w        io.Writer
	out      io.Writer // 首帧提示
	depack   *hpmedia.H264Depacketizer
	limit    int
	offerAt  *atomic.Int64
	wantKey  *atomic.Bool // 通知发送循环尽快发 PLI
	done     func()       // 写满或出错时调用
	frames   int
	lost     int
	written  int64
	writeErr error
}

// packet 处理一个认证成功的视频 RTP 包。
func (d *h264Dump) packet(h hpmedia.RTPHeader, payload []byte) {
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

func (d *h264Dump) announce(unit hpmedia.AccessUnit, size int) {
	var elapsed time.Duration
	if at := d.offerAt.Load(); at != 0 {
		elapsed = time.Since(time.Unix(0, at)).Round(time.Millisecond)
	}
	for _, nal := range unit {
		if nal[0]&0x1f != 7 {
			continue
		}
		if w, h, codec, ok := hpmedia.H264Size(nal); ok {
			_, _ = fmt.Fprintf(d.out, "首帧：%d×%d，编码 %s，%d 字节，距 offer %v\n", w, h, codec, size, elapsed)
			return
		}
	}
	_, _ = fmt.Fprintf(d.out, "首帧：未读到 SPS，%d 字节，距 offer %v\n", size, elapsed)
}
