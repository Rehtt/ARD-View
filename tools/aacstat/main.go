// aacstat 用 FFmpeg 共享库离线解码 ardprobe -hp-audio-dump 生成的音频 dump，只打印统计。
// 输入含 Mac 的系统声音，属于敏感内容：本工具不写 WAV，也不打印样本。
// dump 格式：重复的“u16 大端长度 + AAC-ELD 访问单元”。
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"time"

	"github.com/Rehtt/ard-view/decode"
)

func main() {
	in := flag.String("in", "", "音频 dump 文件（含 Mac 的系统声音，请妥善保管）")
	flag.Parse()
	if *in == "" {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*in); err != nil {
		fmt.Fprintln(os.Stderr, "错误：", err)
		os.Exit(1)
	}
}

func dbfs(v float64) string {
	if v <= 0 {
		return "-inf"
	}
	return fmt.Sprintf("%.1f", 20*math.Log10(v))
}

func run(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	d, err := decode.NewAACELD()
	if err != nil {
		return err
	}
	defer d.Close()

	r := bufio.NewReader(f)
	const secSamples = decode.AACSampleRate // 每声道每秒的采样数
	var (
		units, errs, frames int
		errTexts            []string
		perFrame            = map[int]int{}
		total               int64 // 每声道采样总数
		sumSq, peak         float64
		segSq               []float64
		segN                []int
		pcm                 []int16
		hdr                 [2]byte
		elapsed             time.Duration
	)
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			if err == io.EOF {
				break
			}
			return fmt.Errorf("读取单元长度：%w", err)
		}
		buf := make([]byte, int(hdr[0])<<8|int(hdr[1]))
		if _, err := io.ReadFull(r, buf); err != nil {
			return fmt.Errorf("读取第 %d 个单元：%w", units+1, err)
		}
		units++
		t0 := time.Now()
		pcm, err = d.Decode(buf, pcm[:0])
		elapsed += time.Since(t0)
		if err != nil {
			errs++
			if len(errTexts) < 3 {
				errTexts = append(errTexts, fmt.Sprintf("单元 %d：%v", units, err))
			}
		}
		if len(pcm) == 0 {
			continue
		}
		frames++
		perFrame[len(pcm)/decode.AACChannels]++
		for i, s := range pcm {
			v := float64(s) / 32768
			sumSq += v * v
			peak = math.Max(peak, math.Abs(v))
			seg := int((total + int64(i/decode.AACChannels)) / secSamples)
			for len(segSq) <= seg {
				segSq, segN = append(segSq, 0), append(segN, 0)
			}
			segSq[seg] += v * v
			segN[seg]++
		}
		total += int64(len(pcm) / decode.AACChannels)
	}

	fmt.Printf("单元数 %d，解码出 %d 帧，错误 %d\n", units, frames, errs)
	for _, e := range errTexts {
		fmt.Println("  错误示例：", e)
	}
	if frames == 0 {
		return nil
	}
	type kv struct{ n, c int }
	var common []kv
	for n, c := range perFrame {
		common = append(common, kv{n, c})
	}
	sort.Slice(common, func(i, j int) bool { return common[i].c > common[j].c })
	fmt.Printf("每帧采样数（最常见）：%d（%d 帧）\n", common[0].n, common[0].c)
	fmt.Printf("总时长 %.3f 秒，解码耗时 %v\n", float64(total)/decode.AACSampleRate, elapsed)
	fmt.Printf("整体 RMS %s dBFS，峰值 %s dBFS\n", dbfs(math.Sqrt(sumSq/float64(total*decode.AACChannels))), dbfs(peak))
	fmt.Print("每秒 RMS（dBFS）：")
	for i := range segSq {
		fmt.Printf(" %s", dbfs(math.Sqrt(segSq[i]/float64(segN[i]))))
	}
	fmt.Println()
	return nil
}
