package main

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/Rehtt/ard-view/internal/hpmedia"
)

// audioPT 是 Mac 音频 RTP 的载荷类型（AAC-ELD）。
const audioPT = 101

// checkAudioDump 校验 -hp-audio-dump 相关选项。
func checkAudioDump(hp bool, path string, units int) error {
	if path == "" {
		return nil
	}
	if !hp {
		return errors.New("-hp-audio-dump 需要 -hp")
	}
	if units <= 0 {
		return errors.New("-hp-audio-units 必须大于零")
	}
	return nil
}

// audioDump 把音频 RTP 的解密负载按 u16 大端长度 + 负载写入 w，并累计统计。
// 只在音频接收 goroutine 里使用，统计在该 goroutine 退出后读取。
type audioDump struct {
	w        io.Writer
	limit    int
	done     func() // 写满或出错时调用一次
	stats    audioStats
	written  int64
	writeErr error
	finished bool
}

// packet 处理一个认证成功的音频 RTP 包；非 PT 101 的包只计数。
func (d *audioDump) packet(h hpmedia.RTPHeader, payload []byte) {
	if d.finished {
		return
	}
	if h.PayloadType != audioPT {
		d.stats.otherPT++
		return
	}
	if len(payload) > 0xffff {
		return
	}
	rec := append([]byte{byte(len(payload) >> 8), byte(len(payload))}, payload...)
	n, err := d.w.Write(rec)
	d.written += int64(n)
	if err != nil {
		d.writeErr = err
		d.finished = true
		d.done()
		return
	}
	d.stats.add(h, payload, time.Now())
	if d.stats.units >= d.limit {
		d.finished = true
		d.done()
	}
}

// audioStats 是负载格式的统计；不保存负载内容。
type audioStats struct {
	units          int
	otherPT        int
	first, last    time.Time
	minLen, maxLen int
	sumLen         int64
	tsDiffs        map[uint32]int
	prevTS         uint32
	markers        int
	ssrcs          map[uint32]struct{}
	auSingle       int // 前 2 字节 00 10，且 AU 长度 = 负载长度 − 4
	auMulti        int // AU-headers-length 之后各 AU 长度之和与剩余字节相等
}

func (s *audioStats) add(h hpmedia.RTPHeader, payload []byte, at time.Time) {
	if s.units == 0 {
		s.first, s.minLen = at, len(payload)
		s.tsDiffs = map[uint32]int{}
		s.ssrcs = map[uint32]struct{}{}
	} else {
		s.tsDiffs[h.Timestamp-s.prevTS]++
	}
	s.units++
	s.last, s.prevTS = at, h.Timestamp
	s.minLen = min(s.minLen, len(payload))
	s.maxLen = max(s.maxLen, len(payload))
	s.sumLen += int64(len(payload))
	if h.Marker {
		s.markers++
	}
	s.ssrcs[h.SSRC] = struct{}{}
	if singleAU(payload) {
		s.auSingle++
	}
	if multiAU(payload) {
		s.auMulti++
	}
}

// singleAU 判断负载是否为 00 10 + 一个 2 字节 AU-header，且 AU 长度（高 13 位）= 负载长度 − 4。
func singleAU(p []byte) bool {
	return len(p) >= 4 && p[0] == 0 && p[1] == 0x10 && int(p[2])<<5|int(p[3])>>3 == len(p)-4
}

// multiAU 按 RFC 3640 解析 AU-headers-length（位数，每个 header 16 位：13 位长度 + 3 位序号），
// 判断各 AU 长度之和是否等于 header 段之后的剩余字节。
func multiAU(p []byte) bool {
	if len(p) < 2 {
		return false
	}
	bits := int(p[0])<<8 | int(p[1])
	if bits == 0 || bits%16 != 0 {
		return false
	}
	hdr := bits / 8
	if len(p) < 2+hdr {
		return false
	}
	sum := 0
	for i := 0; i < hdr; i += 2 {
		sum += (int(p[2+i])<<8 | int(p[3+i])) >> 3
	}
	return sum == len(p)-2-hdr
}

// report 打印统计，不打印负载字节。
func (s *audioStats) report(w io.Writer) {
	if s.units == 0 {
		_, _ = fmt.Fprintf(w, "音频：没有收到认证成功的 PT %d 包（其他 PT %d）\n", audioPT, s.otherPT)
		return
	}
	rate := 0.0
	if dt := s.last.Sub(s.first).Seconds(); dt > 0 {
		rate = float64(s.units-1) / dt
	}
	_, _ = fmt.Fprintf(w, "音频：单元 %d，约 %.1f 个/秒，其他 PT %d\n", s.units, rate, s.otherPT)
	_, _ = fmt.Fprintf(w, "音频负载长度：最小 %d，最大 %d，平均 %.1f\n", s.minLen, s.maxLen, float64(s.sumLen)/float64(s.units))
	type kv struct {
		d uint32
		n int
	}
	var diffs []kv
	for d, n := range s.tsDiffs {
		diffs = append(diffs, kv{d, n})
	}
	sort.Slice(diffs, func(i, j int) bool {
		if diffs[i].n != diffs[j].n {
			return diffs[i].n > diffs[j].n
		}
		return diffs[i].d < diffs[j].d
	})
	_, _ = fmt.Fprint(w, "音频时间戳差值（最常见前 3）：")
	for i, e := range diffs {
		if i == 3 {
			break
		}
		_, _ = fmt.Fprintf(w, " %d×%d", e.d, e.n)
	}
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintf(w, "音频 marker 为 1：%d，SSRC 个数：%d\n", s.markers, len(s.ssrcs))
	_, _ = fmt.Fprintf(w, "音频 AU-header 判定：单 AU（00 10，长度 = 负载 − 4）%d/%d，按 AU-headers-length 解析一致 %d/%d\n",
		s.auSingle, s.units, s.auMulti, s.units)
}
