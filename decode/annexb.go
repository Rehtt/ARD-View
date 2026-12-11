package decode

import "bytes"

// SplitAccessUnits 把 Annex B 码流切成访问单元（每个仍带起始码）。
// 遇到 SPS（7）、AUD（9）或 first_mb_in_slice==0 的片（类型 1/5，片头首字节最高位为 1），
// 且当前访问单元已有片时，开始新的访问单元。
func SplitAccessUnits(data []byte) [][]byte {
	type nal struct{ start, hdr, end int } // start 含起始码，hdr 是 NAL 头位置
	var nals []nal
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
		nals = append(nals, nal{start: start, hdr: i + 3})
		i += 3
	}
	if len(nals) == 0 {
		return nil
	}
	nals[len(nals)-1].end = len(data)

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
		t := data[n.hdr] & 0x1f
		switch t {
		case 7, 9:
			if hasSlice {
				flush(n.start)
			}
		case 1, 5:
			if hasSlice && n.hdr+1 < n.end && data[n.hdr+1]&0x80 != 0 {
				flush(n.start)
			}
			hasSlice = true
		}
	}
	flush(len(data))
	return units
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
