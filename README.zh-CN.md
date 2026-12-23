# ARD Viewer

[English](README.md) | 简体中文 | [繁體中文](README.zh-TW.md)

ARD Viewer 是运行在 Windows 上的 Apple 屏幕共享客户端。它连接已开启"屏幕共享"的 Mac，用 Mac 账户登录后显示远程桌面，并支持键盘、鼠标和文本、图片剪贴板。

项目使用 Go 编写，界面基于 [mygo](https://github.com/egoist/mygo) 原生 UI，不依赖 WebView，也不需要 cgo。

> 状态：早期版本。协议实现来自社区逆向资料，不是 Apple 官方规范。目前只在 Apple Silicon（M3）、macOS 27 的 Mac 上实测过，其他机型和系统版本未验证。

## 功能

连接时在"画质"中选择以下四种方式之一：

- **无损**（默认）：标准模式，走 TCP 5900，画面用 zlib 无损编码。
- **Adaptive**：标准模式，画面用 Apple 的 0x3f3 有损瓦片编码，带宽更低。
- **虚拟显示器**（实验性）：Adaptive 画面跑在 Mac 新建的虚拟显示器上，远程分辨率可以跟随窗口大小，也可以固定。会话期间 Mac 的物理屏会被隐藏。需要 Mac 支持虚拟显示器（Apple Silicon）；这是非官方组合，只有 zDesk 在 macOS 26 上测过。
- **高性能**（实验性）：Mac 通过 UDP/SRTP 推送 H.264 或 HEVC 视频和 AAC-ELD 音频。编码在设备配置里选：H.264 是 4:2:0，显卡硬解；HEVC 是 4:4:4，文字更清楚、带宽更小，但多数显卡不能硬解 4:4:4，会用 CPU 软解。
  - 视频默认用 D3D11VA 硬解，硬解不可用时回落到软解。
  - 有声音，用 waveOut 播放。
  - 远程分辨率可以跟随窗口大小，也可以固定。
  - 需要 FFmpeg DLL，Release 压缩包已附带。

标准模式的功能：

- 远程画面显示，键盘、鼠标、滚轮输入。
- 文本和图片剪贴板双向同步（Mac 的 PNG/TIFF 统一转 PNG，本地 PNG/位图以 PNG 发给 Mac；文本超过 1 MB、图片超过 15 MB 或整条剪贴板超过 16 MB 时忽略；不同步文件引用）。可在"输入 > 剪贴板"里分别关闭本机→Mac、Mac→本机。
- 缩放：100%、75%、50% 或适应窗口。缩小时由 Mac 先缩小再编码，节省带宽。虚拟显示器模式改用分辨率，没有缩放。
- 多显示器：在"显示器"菜单中切换要看的屏幕，或显示全部显示器。虚拟显示器模式下不可用。

两种模式都支持：

- 修饰键预设：可在 PC 键位和 Mac 键位之间切换。输入设置和键位预设会保存。
- 系统键转发：可选把 Win、Alt+Tab、Alt+Esc、Ctrl+Esc、Alt+Space 发给 Mac。这一功能用低级键盘钩子实现，默认关闭。Ctrl+Alt+Del 无法拦截。
- 状态栏：可显示帧率、延迟、网速、时长和内存。
- 会话窗口可按设备设置为普通窗口、窗口全屏或全屏。窗口大小可选择固定大小、记住上次的大小和位置或最大化。从托盘连接时也使用这些设置。
- 设备管理：保存设备列表，支持搜索。勾选"保存密码"后，密码存入 Windows 凭据管理器，不写入配置文件。每台设备单独记住画质、缩放，高性能的编码，以及高性能和虚拟显示器的分辨率。设备配置里画质选项悬停时显示各模式说明。
- 多语言：界面支持英语、简体中文、繁体中文，可在主界面“设置”中切换，默认跟随系统。

## 使用前提

- Windows，amd64。
- 在 Mac 的"系统设置 → 通用 → 共享"中开启"屏幕共享"或"远程管理"。
- 在"远程管理"的访问列表中加入要登录的账户，并至少授予"观察"和"控制"权限。密码错误和账户没有权限时，Mac 返回的结果相同，登录失败时请两者都检查。
- 网络：标准模式需要能访问 Mac 的 TCP 5900。高性能模式还要求 Windows 防火墙放行入站 UDP 5900–5901。经虚拟组网连接时，主机地址要填 Mac 在虚拟网里的地址。
- 安全：建议经 VPN 或 Tailscale 等虚拟组网访问，**不要把 5900 端口直接暴露到公网**。

## 下载与运行

从 [Releases](https://github.com/Rehtt/ard-view/releases) 下载 `ARD-Viewer-<版本>-windows-amd64.zip`，解压后运行 `ARD Viewer.exe`。压缩包已包含高性能模式需要的 FFmpeg DLL 和许可证文本。

也可以用 [Scoop](https://scoop.sh/) 安装：

```powershell
scoop bucket add scoop-rehtt https://github.com/Rehtt/scoop-rehtt.git
scoop install scoop-rehtt/ard-view
```

自行从源码构建时，标准模式只需要 `ard.exe` 一个文件。要使用高性能模式，还需要把以下 FFmpeg 共享库放到 exe 所在目录：

- `avutil-60.dll`
- `swresample-6.dll`
- `swscale-9.dll`
- `avcodec-62.dll`

可以使用本仓库的自编译脚本生成（见下文），也可以使用 BtbN 发布的 FFmpeg 8.1 `lgpl-shared` 构建。

## 从源码构建

需要 Go 1.27.3 或更高版本。mygo 的命令行工具已在 `go.mod` 中用 `tool` 指令声明，通过 `go tool mygo` 调用，不需要单独安装。`make lint` 还需要安装 [golangci-lint](https://golangci-lint.run/)。

```sh
git clone https://github.com/Rehtt/ard-view.git
cd ard-view

make test            # 运行全部测试，不打开窗口
make lint            # go vet 和 golangci-lint
make build-windows   # 生成 build/ard.exe（禁用 cgo，窗口子系统）
make package         # 用 mygo build 打包到 build/package/windows-amd64/
```

可以在 WSL 或 Linux 上交叉编译 Windows 版本，不需要 Windows 开发环境。`make package` 会把 `resources/windows-amd64/` 中的文件复制到 exe 旁边。把 `build/ffmpeg-dist/` 的内容复制到这个目录后再打包，得到的结果与 Release 相同。

### 自编译 FFmpeg（可选）

`make ffmpeg` 使用 mingw-w64 交叉编译精简版 FFmpeg 8.1.4，只包含 H.264、HEVC、AAC 解码以及 D3D11VA/DXVA2 硬解，许可证为 LGPL 2.1+。

```sh
sudo pacman -S --needed gcc mingw-w64-gcc nasm make diffutils   # Arch 示例
mkdir -p build/ffmpeg-dl
curl -fL -o build/ffmpeg-dl/ffmpeg-8.1.4.tar.xz https://ffmpeg.org/releases/ffmpeg-8.1.4.tar.xz
make ffmpeg
```

脚本会校验 tarball 的 SHA-256，编译后把 DLL 和许可证文件放到 `build/ffmpeg-dist/`。

### 发布

推送 `v` 开头的注释 tag 会触发 `.github/workflows/release.yml`：编译 FFmpeg DLL，运行测试，用 `mygo build` 打包 Windows 版本，并创建 GitHub Release。Release 标题取 tag 消息的第一行，正文取其余部分。带 `-` 的版本号（如 `v0.2.0-beta.1`）会标记为预发布。

```sh
git tag -a v0.1.0 -F release-notes.md   # 第一行是标题，空一行后是正文
git push origin v0.1.0
```

轻量 tag（`git tag v0.1.0`）没有消息，workflow 会直接失败。

## 目录结构

```
cmd/ard/          应用入口
ui/               mygo 视图和无窗口测试
internal/         协议与会话实现（不依赖 mygo）
  remote/         建立 TCP 连接并完成认证
  rfb/            RFB 版本握手和消息读写
  auth/           Apple 认证（类型 33、36 的 SRP-6a 和 RSA1 封装）
  record/         AES-128-CBC 记录层
  session/        会话流程
  mvs/            Adaptive（0x3f3）瓦片解码
  hpmedia/        高性能模式：offer/应答、SRTP、H.264 和 HEVC 解包
  hpstream/       高性能模式：UDP 收发
  frames/         读 goroutine 与 UI 线程之间交接画面帧
  audioout/       音频输出
  input/          键位映射与坐标换算
  profiles/       设备配置持久化
  winhook/        Windows 低级键盘钩子
  tcpinfo/        读取 TCP 延迟
decode/           通过 FFmpeg 解码 H.264、HEVC 与 AAC
tools/            独立命令行工具
  ardprobe/       协议探测：列出认证类型、登录、保存首帧
  ffmpeg/         FFmpeg 自编译脚本
  h264png/        离线把 H.264 或 HEVC 码流的指定帧解成 PNG
  aacstat/        离线统计音频 dump 的解码结果
  genicon/        生成应用图标
resources/        随应用打包的资源
PROJECT.md        技术选型、架构和阶段计划
```

`internal/` 不依赖 mygo。`ui/` 只负责显示和采集输入。

## 协议资料与许可

协议细节参考了以下社区资料，实现时以目标 Mac 的实测结果为准：

- [zDesk](https://github.com/andrewtheguy/zdesk)（MIT）：标准模式协议文档，并移植了部分代码。`internal/mvs/`、`internal/hpmedia/` 中的移植代码附有 `LICENSE-zdesk`。
- [Pomona](https://github.com/dehesselle/pomona)（MIT）：标准模式协议文档。
- [iShareScreen](https://github.com/renegadelink/isharescreen)（AGPL-3.0）：只作为协议资料参考，没有复制其代码。

## 许可证

本项目以 [MIT 许可证](LICENSE) 发布。

第三方组件：

- [mygo](https://github.com/egoist/mygo)、[pion/rtp](https://github.com/pion/rtp)、[pion/srtp](https://github.com/pion/srtp)：MIT。
- `golang.org/x/sys`、`golang.org/x/term`：BSD-3-Clause。
- FFmpeg：LGPL 2.1+。程序只在运行时动态加载 DLL，不静态链接。编译时关闭了 GPL、version3 和 nonfree 选项。Release 压缩包附带 `COPYING.LGPLv2.1` 和 `FFMPEG-BUILD.txt`，后者记录了源码地址、SHA-256 和 configure 参数。
- mingw-w64 winpthreads：静态链接进 FFmpeg DLL，压缩包附带其许可证 `COPYING.MinGW-w64-runtime.txt`。
