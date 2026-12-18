package decode

import "bytes"

// annexBNAL 是 Annex B 码流里的一个 NAL：start 含起始码，hdr 是 NAL 头位置，end 是下一个起始码或数据末尾。
type annexBNAL struct{ start, hdr, end int }

// scanNALs 按 00 00 01 起始码切出所有 NAL（4 字节起始码的前导 0 算进 start）。
func scanNALs(data []byte) []annexBNAL {
	var nals []annexBNAL
	for i := 0; i+3 <= len(data); {
		if !bytes.HasPrefix(data[i:], []byte{0, 0, 1}) {
			i++
			continue
		}
		start := i
		if i > 0 && data[i-1] == 0 {
			start = i - 1
		}
		if len(nals) > 0 {
			nals[len(nals)-1].end = start
		}
		nals = append(nals, annexBNAL{start: start, hdr: i + 3})
		i += 3
	}
	if len(nals) > 0 {
		nals[len(nals)-1].end = len(data)
	}
	return nals
}

// splitUnits 按 begin 的判断切访问单元：begin(n) 返回 (是否开新单元, 是否是片)。
// 当前单元已有片且 begin 要求开新单元时，在该 NAL 的起始码前切开。
func splitUnits(data []byte, nals []annexBNAL, begin func(n annexBNAL) (newUnit, slice bool)) [][]byte {
	var units [][]byte
	cur, hasSlice := 0, false
	flush := func(upTo int) {
		if upTo > cur {
			units = append(units, data[cur:upTo])
		}
		cur, hasSlice = upTo, false
	}
	for _, n := range nals {
		if n.hdr >= n.end {
			continue
		}
		newUnit, slice := begin(n)
		if newUnit && hasSlice {
			flush(n.start)
		}
		if slice {
			hasSlice = true
		}
	}
	flush(len(data))
	return units
}

// SplitAccessUnits 把 H.264 Annex B 码流切成访问单元（每个仍带起始码）。
// 遇到 SPS（7）、AUD（9）或 first_mb_in_slice==0 的片（类型 1/5，片头首字节最高位为 1），
// 且当前访问单元已有片时，开始新的访问单元。
func SplitAccessUnits(data []byte) [][]byte {
	nals := scanNALs(data)
	if len(nals) == 0 {
		return nil
	}
	return splitUnits(data, nals, func(n annexBNAL) (bool, bool) {
		switch data[n.hdr] & 0x1f {
		case 7, 9:
			return true, false
		case 1, 5:
			return n.hdr+1 < n.end && data[n.hdr+1]&0x80 != 0, true
		}
		return false, false
	})
}

// SplitHEVCAccessUnits 把 HEVC Annex B 码流切成访问单元（每个仍带起始码）。
// NAL 类型取头两字节的 (b0>>1)&0x3f。遇到 VPS/SPS/PPS（32–34）、AUD（35）、前缀 SEI（39），
// 或 first_slice_segment_in_pic_flag==1 的片（类型 0–31，两字节 NAL 头后的首位为 1），
// 且当前访问单元已有片时，开始新的访问单元。后缀 SEI（40）留在当前单元。
func SplitHEVCAccessUnits(data []byte) [][]byte {
	nals := scanNALs(data)
	if len(nals) == 0 {
		return nil
	}
	return splitUnits(data, nals, func(n annexBNAL) (bool, bool) {
		switch t := (data[n.hdr] >> 1) & 0x3f; {
		case t >= 32 && t <= 35, t == 39:
			return true, false
		case t <= 31:
			return n.hdr+2 < n.end && data[n.hdr+2]&0x80 != 0, true
		}
		return false, false
	})
}

// Diff 比较两段等长的 RGBA 数据，返回每通道最大绝对差和 RGB 三通道的平均绝对差。
func Diff(a, b []byte) (maxDiff [4]int, meanRGB float64) {
	n := min(len(a), len(b))
	var sum, cnt int
	for i := 0; i < n; i++ {
		x := int(a[i]) - int(b[i])
		if x < 0 {
			x = -x
		}
		c := i & 3
		maxDiff[c] = max(maxDiff[c], x)
		if c < 3 {
			sum += x
			cnt++
		}
	}
	if cnt > 0 {
		meanRGB = float64(sum) / float64(cnt)
	}
	return
}
