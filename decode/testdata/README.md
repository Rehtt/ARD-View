# decode 测试数据

全部由 ffmpeg 合成（`gradients`），不含任何屏幕内容。使用 Windows 版 FFmpeg 6.1.1 生成。
参考 RGBA 只保留第 5 帧（最后一帧），用 gzip 压缩，以控制仓库体积。

```sh
SRC="gradients=size=320x240:rate=25:duration=0.2:seed=7:speed=0.05"
# 有限范围
ffmpeg -f lavfi -i "$SRC" -frames:v 5 -c:v libx264 -bf 0 -pix_fmt yuv420p -color_range tv -colorspace bt709 -f h264 tv.h264
# 全范围（ffprobe 报告 yuvj420p / pc / bt709）
ffmpeg -f lavfi -i "$SRC" -frames:v 5 -c:v libx264 -bf 0 -pix_fmt yuvj420p -color_range pc -colorspace bt709 -f h264 pc.h264
# 参考 RGBA（k 取 tv 或 pc），再取最后一帧（307200 字节）并压缩
ffmpeg -i k.h264 -vf "scale=in_range=k:in_color_matrix=bt709:out_range=pc:flags=bilinear+accurate_rnd+full_chroma_int,format=rgba" -f rawvideo k.rgba
tail -c 307200 k.rgba | gzip -9 -n > k.last.rgba.gz
```

注意：最初用的 testsrc2 含尖锐的彩色边缘，FFmpeg 6.1 命令行与 8.1 库的色度上采样实现不同，边缘像素最大差可达 100 以上（平均差仍小于 1）；改用平滑的 gradients 后最大差为 1，因此范围或矩阵用错时仍能被 ≤3 的阈值发现。

## HEVC 测试码流

`hevc-444-64x48.h265`、`wlshare-hevc-444-321x181.h265` 取自 zDesk 的 `tests/fixtures/`（MIT 许可，Copyright (c) 2026 Andrew Chen），
均为 8-bit 4:4:4 的 HEVC Range Extensions 码流，FFmpeg 软解输出 `yuv444p`。
前者 3 个访问单元（64×48），后者 12 个访问单元（321×181，含两组 VPS/SPS/PPS + IDR）。没有参考 RGBA，测试只检查帧数、尺寸和图像不是单一颜色。
