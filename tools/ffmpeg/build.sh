#!/usr/bin/env bash
# 用 mingw-w64 交叉编译精简版 FFmpeg（LGPL，仅含 H.264/HEVC/AAC 解码与 D3D11VA/DXVA2）。
# 从仓库根目录运行：bash tools/ffmpeg/build.sh
set -euo pipefail

VERSION="8.1.4"
SHA256="8155bdaf6640bfcec206d543a152832d1737a225eb64edf7d9e4f912f0f04bac"
URL="https://ffmpeg.org/releases/ffmpeg-${VERSION}.tar.xz"
CROSS="x86_64-w64-mingw32-"
DLLS=(avcodec-62.dll avutil-60.dll swscale-9.dll swresample-6.dll)

ROOT="$(pwd)"
TARBALL="$ROOT/build/ffmpeg-dl/ffmpeg-${VERSION}.tar.xz"
SRC="$ROOT/build/ffmpeg-src/ffmpeg-${VERSION}"
OBJ="$ROOT/build/ffmpeg-obj"
OUT="$ROOT/build/ffmpeg-out"
DIST="$ROOT/build/ffmpeg-dist"
WINPTHREADS_LICENSE="/usr/share/licenses/mingw-w64-winpthreads/COPYING.MinGW-w64-runtime.txt"

# 1. 检查依赖
missing=0
for tool in "${CROSS}gcc" nasm make; do
	if ! command -v "$tool" >/dev/null 2>&1; then
		echo "缺少依赖：$tool" >&2
		missing=1
	fi
done
if [ "$missing" -ne 0 ]; then
	echo "请先安装：sudo pacman -S --needed gcc mingw-w64-gcc nasm make diffutils" >&2
	exit 1
fi

# 2. 校验 tarball，按需解压
if [ ! -f "$TARBALL" ]; then
	echo "找不到 $TARBALL" >&2
	exit 1
fi
actual="$(sha256sum "$TARBALL" | cut -d' ' -f1)"
if [ "$actual" != "$SHA256" ]; then
	echo "sha256 不匹配：期望 $SHA256，实际 $actual" >&2
	exit 1
fi
if [ ! -d "$SRC" ]; then
	mkdir -p "$ROOT/build/ffmpeg-src"
	tar -xf "$TARBALL" -C "$ROOT/build/ffmpeg-src"
fi

# 3. 源码树之外编译，obj 与 out 每次清空
rm -rf "$OBJ" "$OUT"
mkdir -p "$OBJ" "$OUT"

CONFIGURE_ARGS=(
	--target-os=mingw32 --arch=x86_64 "--cross-prefix=${CROSS}"
	"--prefix=$OUT"
	--enable-shared --disable-static
	--disable-autodetect --disable-everything
	--disable-programs --disable-doc --disable-network
	--disable-avformat --disable-avdevice --disable-avfilter
	--enable-avcodec --enable-avutil --enable-swscale --enable-swresample
	# --disable-autodetect 会关掉 w32threads，必须显式打开，否则 H.264 软解只有单线程
	--enable-w32threads
	--enable-d3d11va --enable-dxva2
	--enable-decoder=h264,hevc,aac
	--enable-parser=h264,hevc,aac
	# 走 hw_device_ctx 时 FFmpeg 用的是 *_d3d11va2
	--enable-hwaccel=h264_d3d11va,h264_d3d11va2,hevc_d3d11va,hevc_d3d11va2,h264_dxva2,hevc_dxva2
	--extra-ldflags=-static-libgcc
	# mingw-w64 的 gcc 用 posix 线程模型，会隐式导入 libwinpthread-1.dll，这里改为静态链接
	--extra-libs=-l:libwinpthread.a
)

echo "configure 参数：${CONFIGURE_ARGS[*]}"
(cd "$OBJ" && "$SRC/configure" "${CONFIGURE_ARGS[@]}")

# 5. 编译并安装
(cd "$OBJ" && make -j"$(nproc)" && make install)

# 6. 生成分发包
rm -rf "$DIST"
mkdir -p "$DIST"
for dll in "${DLLS[@]}"; do
	if [ ! -f "$OUT/bin/$dll" ]; then
		echo "缺少产物：$OUT/bin/$dll" >&2
		exit 1
	fi
	cp "$OUT/bin/$dll" "$DIST/"
done
cp "$SRC/COPYING.LGPLv2.1" "$DIST/"
if [ ! -f "$WINPTHREADS_LICENSE" ]; then
	echo "找不到 winpthreads 许可文本：$WINPTHREADS_LICENSE" >&2
	exit 1
fi
cp "$WINPTHREADS_LICENSE" "$DIST/"
cat >"$DIST/FFMPEG-BUILD.txt" <<TXT
FFmpeg ${VERSION}
源码：${URL}
sha256：${SHA256}
许可证：LGPL 2.1+
静态链接 mingw-w64 winpthreads，许可证见 COPYING.MinGW-w64-runtime.txt
编译器：$("${CROSS}gcc" --version | head -n1)
configure 参数：
${CONFIGURE_ARGS[*]}
TXT

# 7. 检查
for dll in "${DLLS[@]}"; do
	echo "== $dll 依赖 =="
	deps="$("${CROSS}objdump" -p "$DIST/$dll" | grep 'DLL Name' || true)"
	echo "$deps"
	if echo "$deps" | grep -qiE 'libgcc|libwinpthread|libstdc\+\+'; then
		echo "错误：$dll 依赖了 libgcc/libwinpthread/libstdc++" >&2
		exit 1
	fi
done

CONFIG_H="$OBJ/config.h"
for flag in CONFIG_GPL CONFIG_VERSION3 CONFIG_NONFREE; do
	if ! grep -qE "^#define ${flag} 0$" "$CONFIG_H"; then
		echo "错误：$flag 不为 0" >&2
		exit 1
	fi
done
for flag in HAVE_W32THREADS CONFIG_D3D11VA; do
	if ! grep -qE "^#define ${flag} 1$" "$CONFIG_H"; then
		echo "错误：$flag 不为 1" >&2
		exit 1
	fi
done

total=0
for dll in "${DLLS[@]}"; do
	size="$(stat -c %s "$DIST/$dll")"
	total=$((total + size))
	echo "$dll  $size 字节"
done
echo "合计  $total 字节"
echo "分发包：$DIST"
