package decode

import (
	"bytes"
	"testing"
)

// annexBStream 把每个 NAL（含头）加上 4 字节起始码拼成码流。
func annexBStream(nals ...[]byte) []byte {
	var out []byte
	for _, n := range nals {
		out = append(out, 0, 0, 0, 1)
		out = append(out, n...)
	}
	return out
}

func TestSplitAccessUnitsH264(t *testing.T) {
	sps, pps := []byte{0x67, 1}, []byte{0x68, 1}
	idr := []byte{0x65, 0x88, 1} // first_mb_in_slice=0
	p0 := []byte{0x41, 0x9a, 1}  // first_mb_in_slice=0
	p1 := []byte{0x41, 0x1a, 1}  // 同一帧的后续片
	aud := []byte{0x09, 0x10}
	units := SplitAccessUnits(annexBStream(sps, pps, idr, aud, p0, p1, aud, p0))
	want := [][]byte{
		annexBStream(sps, pps, idr),
		annexBStream(aud, p0, p1),
		annexBStream(aud, p0),
	}
	checkUnits(t, units, want)
	if SplitAccessUnits([]byte{1, 2, 3}) != nil {
		t.Error("没有起始码时应返回 nil")
	}
}

func TestSplitHEVCAccessUnits(t *testing.T) {
	vps, sps, pps := []byte{0x40, 1, 0x0c}, []byte{0x42, 1, 0x01}, []byte{0x44, 1, 0xc1}
	aud := []byte{0x46, 1, 0x50}
	prefixSEI, suffixSEI := []byte{0x4e, 1, 5}, []byte{0x50, 1, 5}
	idr := []byte{0x28, 1, 0xaf}     // 类型 20（IDR_N_LP），first_slice_segment_in_pic_flag=1
	idrMore := []byte{0x28, 1, 0x2f} // 同一帧的后续片段，flag=0
	trail := []byte{0x02, 1, 0xd0}   // 类型 1（TRAIL_R），flag=1

	t.Run("参数集和切片", func(t *testing.T) {
		got := SplitHEVCAccessUnits(annexBStream(vps, sps, pps, idr, idrMore, trail, trail, vps, sps, pps, idr))
		checkUnits(t, got, [][]byte{
			annexBStream(vps, sps, pps, idr, idrMore),
			annexBStream(trail),
			annexBStream(trail),
			annexBStream(vps, sps, pps, idr),
		})
	})
	t.Run("AUD 和 SEI", func(t *testing.T) {
		got := SplitHEVCAccessUnits(annexBStream(aud, vps, sps, pps, prefixSEI, idr, suffixSEI, aud, prefixSEI, trail, suffixSEI))
		checkUnits(t, got, [][]byte{
			annexBStream(aud, vps, sps, pps, prefixSEI, idr, suffixSEI),
			annexBStream(aud, prefixSEI, trail, suffixSEI),
		})
	})
	t.Run("3 字节起始码", func(t *testing.T) {
		data := bytes.Join([][]byte{{0, 0, 1}, trail, {0, 0, 1}, trail}, nil)
		checkUnits(t, SplitHEVCAccessUnits(data), [][]byte{
			append([]byte{0, 0, 1}, trail...),
			append([]byte{0, 0, 1}, trail...),
		})
	})
	t.Run("空和截断", func(t *testing.T) {
		if SplitHEVCAccessUnits(nil) != nil || SplitHEVCAccessUnits([]byte{1, 2, 3}) != nil {
			t.Error("没有起始码时应返回 nil")
		}
		// 只有一个字节的 NAL 头、没有切片头：不 panic，也不开新单元。
		got := SplitHEVCAccessUnits(annexBStream(trail, []byte{0x02}))
		checkUnits(t, got, [][]byte{annexBStream(trail, []byte{0x02})})
	})
}

func TestSplitHEVCFixtures(t *testing.T) {
	for name, want := range map[string]int{"hevc-444-64x48.h265": 3, "wlshare-hevc-444-321x181.h265": 12} {
		data := readFile(t, name)
		units := SplitHEVCAccessUnits(data)
		if len(units) != want {
			t.Errorf("%s：访问单元数 = %d，应为 %d", name, len(units), want)
		}
		if !bytes.Equal(bytes.Join(units, nil), data) {
			t.Errorf("%s：切分后拼接与原码流不同", name)
		}
	}
}

func checkUnits(t *testing.T, got, want [][]byte) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("访问单元数 = %d，应为 %d", len(got), len(want))
	}
	for i := range want {
		if !bytes.Equal(got[i], want[i]) {
			t.Errorf("第 %d 个访问单元 = % x，应为 % x", i, got[i], want[i])
		}
	}
}
