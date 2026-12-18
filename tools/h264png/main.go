// h264png 用 FFmpeg 共享库离线解码 H.264 或 HEVC 的 Annex B 文件，把指定帧写成 PNG。
// 只打印尺寸、帧数、耗时、差异统计和格式信息，不打印像素内容。
package main

import (
	"flag"
	"fmt"
	"image"
	"image/png"
	"os"
	"time"

	"github.com/Rehtt/ard-view/decode"
)

func main() {
	in := flag.String("in", "", "Annex B 输入文件")
	out := flag.String("out", "", "输出 PNG")
	frameN := flag.Int("frame", 1, "写出第 N 帧（从 1 起）")
	last := flag.Bool("last", false, "写出最后一帧")
	compare := flag.String("compare", "", "与同尺寸的 RGBA 原始文件比较")
	codec := flag.String("codec", "h264", "编码：h264 或 hevc")
	flag.Parse()
	if *in == "" || *out == "" || (*codec != "h264" && *codec != "hevc") {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*in, *out, *codec, *frameN, *last, *compare); err != nil {
		fmt.Fprintln(os.Stderr, "错误：", err)
		os.Exit(1)
	}
}

func run(in, out, codec string, frameN int, useLast bool, compare string) error {
	data, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	newDec, split := decode.NewH264, decode.SplitAccessUnits
	if codec == "hevc" {
		newDec, split = decode.NewHEVC, decode.SplitHEVCAccessUnits
	}
	d, err := newDec()
	if err != nil {
		return err
	}
	defer d.Close()

	units := split(data)
	frames := 0
	var elapsed time.Duration
	var pick, lastImg *decodedImage
	for _, u := range units {
		t0 := time.Now()
		img, err := d.Decode(u)
		elapsed += time.Since(t0)
		if err != nil {
			return fmt.Errorf("第 %d 个访问单元：%w", frames+1, err)
		}
		if img == nil {
			continue
		}
		frames++
		lastImg = &decodedImage{img}
		if frames == frameN {
			pick = lastImg
		}
	}
	fmt.Printf("访问单元 %d 个，解出 %d 帧\n", len(units), frames)
	if frames == 0 {
		return fmt.Errorf("没有解出任何帧")
	}
	fmt.Printf("总解码时间 %v，平均每帧 %.2f ms\n", elapsed, float64(elapsed.Microseconds())/1000/float64(frames))
	if useLast {
		pick = lastImg
	}
	if pick == nil {
		return fmt.Errorf("只有 %d 帧，没有第 %d 帧", frames, frameN)
	}
	info := d.Info()
	b := pick.Bounds()
	fmt.Printf("尺寸 %dx%d，像素格式 %s，color_range %d，colorspace %d\n", b.Dx(), b.Dy(), info.PixFmt, info.ColorRange, info.Colorspace)

	if compare != "" {
		ref, err := os.ReadFile(compare)
		if err != nil {
			return err
		}
		if len(ref) != len(pick.Pix) {
			return fmt.Errorf("参考文件大小 %d，与图像 %d 不同", len(ref), len(pick.Pix))
		}
		maxD, mean := decode.Diff(pick.Pix, ref)
		fmt.Printf("与参考的差异：每通道最大 R=%d G=%d B=%d A=%d，RGB 平均 %.3f\n", maxD[0], maxD[1], maxD[2], maxD[3], mean)
	}

	f, err := os.Create(out)
	if err != nil {
		return err
	}
	if err := png.Encode(f, pick.RGBA); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

type decodedImage struct{ *image.RGBA }
