# ARD Windows 客户端：项目计划

## 1. 目标

在 Windows 上用 Go 实现一个桌面客户端，连接已开启"屏幕共享"的 Mac，用 **Mac 账户**登录，看到远程桌面并用键盘鼠标操作。GUI 使用 [mygo](https://github.com/egoist/mygo) 原生 UI（`ui` 包，GPU 绘制，不用 WebView）。

### 首版范围

- Apple 屏幕共享**标准模式**：只走 TCP 5900，RFB `003.889`，Apple 认证，AES-128-CBC 记录层。
- 远程画面显示、键盘、鼠标、滚轮。
- 文本和图片剪贴板双向同步。
- 连接管理：主机列表、用户名记忆，密码存入系统凭据库（可选）。

### 不在首版范围

- 音频：标准模式不做。~~包括第 4 阶段~~：2026-12-11 用户改为高性能模式要做音频（见第 4 阶段的 FFmpeg 自编译待办）。
- 高性能模式（UDP/SRTP、HEVC 4:4:4 视频），放到第 4 阶段单独评估。
- Apple Remote Desktop App 的管理功能（3283 端口：推送文件、远程执行命令、生成报告）。
- 文件传输、多会话并行、macOS/Linux 客户端。
- Type 35（Kerberos）认证。

### 协议资料说明

协议细节来自社区逆向资料，不是 Apple 官方规范：

- zDesk 的 `docs/apple-vnc-889.md`（MIT，在 macOS 26.5–26.6 虚拟机上实测，标准模式写得最细）。
- Pomona 的 `docs/protocol.md`（MIT，只做标准模式，内容基于 zDesk 并补充了实测）。
- iShareScreen 的 `docs/apple_vnc_rfc.md`（AGPL，偏重高性能模式；有几处已被 zDesk 实测推翻，见下）。

各来源有冲突时，以实测结论为准；最终以目标 Mac 的实测结果为准。

### 已核对的协议要点（标准模式）

实现时按下列结论执行，不按 iShareScreen 文档中被推翻的写法：

- **标准模式共享物理屏幕**：不发送 `SetDisplayConfiguration`（0x1d），那是高性能模式创建虚拟显示器用的。
- **ClientInit 发 `0x81`**：`0x01` 共享屏幕，`0x80` 请求扩展 ServerInit。不设 `0x40`，以免触发 session-select。
- **扩展 ServerInit**：name 字段前 22 字节是结构：`u16 0`、`u32 flags`、16 字节"可接受的客户端消息类型"位图，之后才是名字。
- **明文 prelude**：依次连续发送 ViewerInfo（固定 66 字节）、SetMode(1)、AutoPasteboard(1)、SetEncryption 命令 1、SetEncryption 命令 2，中间不等待回复。随后读到 0x44f rekey 为止，期间可能收到 Bell 或 MiscStatus，需要跳过。
- **SetEncodings 只能在记录层建立之后发**：明文阶段发送会导致拿不到画面。
- **记录层**：一条消息可以跨多条记录，一条记录也可能含上一条消息的结尾和下一条消息的开头。必须把记录体拼接成连续字节流后再按 RFB 解析，不能把一条记录当作一条消息。
- **arming 时机**：收到第一个 AppleDisplayLayout（0x451）之后，才发送 `AutoFrameBufferUpdate`（0x09，`u16 version=1`、`u32` 间隔微秒、x/y/w/h），并补一次非增量 `FramebufferUpdateRequest`。之后每收到一个 0x451 都要重新 arming。间隔填 `0xffffffff` 表示关闭推送，不是"所有屏幕"。
- **Mac 写更新时不读输入**：读 goroutine 必须持续读 socket，不能因为解码或绘制而阻塞。
- **未知消息类型无法确定长度**：Apple 自己的客户端遇到未知的服务端消息类型就断开，本项目也一样，不猜长度。SetEncodings 里只声明能读取或能跳过的编码。
- **指针掩码**：bit 1 是右键，bit 2 是中键，与标准 RFB 相反。滚轮用 0x17 的 scroll-wheel 事件（58 字节），不用掩码里的滚轮位。
- **修饰键 keysym**：`Alt_L/R`、`Super_L/R` 到 Mac 上都是 Command，`Meta_L/R` 是 Option。所以 PC 键盘的 Alt 要发成 Meta。
- **Type 30 实测参数**：macOS 26 用 RFC 5054 的 4096 位群、`g=5`，凭据用 AES-128-**ECB** 加密，密钥为 `MD5(左补零到密钥长度的共享密钥)`。iShareScreen 文档写的 1024 位群和 CBC 不对。
- **登录失败不区分原因**：密码错误和账户没有远程管理权限，返回的结果相同。Mac 的"远程管理"里要把账户加入访问列表，并至少授予"观察"和"控制"权限。

## 2. 技术选型

| 项 | 选择 | 说明 |
|---|---|---|
| 语言 | Go ≥ 1.27.3 | mygo 的 `go.mod` 要求 1.27.3，本机当前是 1.27.1，需要升级 |
| GUI | `github.com/egoist/mygo`，固定在 `v1.0.0-beta.10` | MIT 许可。原生 UI 不需要 cgo。仍处于 beta，升级前先看 release notes |
| 画面显示 | `ui.NewBitmap` + `Bitmap.Update(*image.RGBA)`，通过 `Window.Update` 在主线程提交 | `Update` 直接使用传入的 RGBA 缓冲，不做拷贝，所以必须用双缓冲。`UpdateYUV` 只接受 4:2:0（NV12/I420），不能直接显示 4:4:4 解码帧 |
| 输入 | `Element.OnPointer` / `OnScroll` / `OnKey` / `OnKeyUp`，配合 `Focusable()` | `KeyEvent.Physical` 给出物理键位，用来做键位映射 |
| 剪贴板 | mygo 的 Clipboard 模块（`OnChanged`） | |
| 密码学 | 标准库 `crypto/rsa`、`crypto/aes`、`crypto/sha1`、`crypto/sha256`、`crypto/sha512`、`crypto/md5`、`crypto/pbkdf2`、`math/big` | SRP-6a 自己实现，不引入第三方 SRP 库 |
| 构建 | `mygo build -platform windows/amd64` | 在 WSL 中开发和交叉编译，到 Windows 上运行验收 |
| 第 4 阶段原生解码 | mygo `ffi` 包绑定 C 库（FFmpeg 等） | 不需要 cgo，接口仍是 experimental |

### 许可约束

iShareScreen 和 Pippin 是 AGPL-3.0。本项目**只参考协议文档，不复制它们的代码**。可以把它们当作抓包对照和互操作测试的工具。

## 3. 架构

```
cmd/ard/                 mygo 应用入口
internal/
  rfb/                   RFB 基础：版本握手、消息读写、像素格式
  auth/                  Apple 认证
    srp/                 SRP-6a（4096 位群，g=5，SHA-512，PBKDF2-HMAC-SHA512）
    rsa1/                Type 33：RSA1 信封与 DER 公钥请求
    dh/                  Type 30（遗留方案，最后实现，默认不选）
  record/                AES-128-CBC 记录层：0x44f 重新分配密钥、SHA-1 校验、序号
  session/               会话流程：ServerInit、明文 prelude、SetPixelFormat、SetEncodings、按 0x451 arming
  encoding/              服务端编码：Raw、zlib(0x06)、ZRLE(16)、CursorImage(0x450)、AppleDisplayLayout(0x451) 及元数据；后续加 0x3f3
  framebuffer/           帧缓冲与双缓冲，记录脏区域
  input/                 Windows 键位到 X keysym 的映射，修饰键状态，坐标换算（scaled/backing）
  clipboard/             剪贴板同步（AutoPasteboard 0x15）
  config/                连接配置与凭据存储
ui/                      mygo 视图：连接页、会话窗口、状态栏
ui/locales/              界面文字的多语言目录（en、zh-Hans、zh-Hant），catalog_gen.go 由 go tool mygo generate 生成
tools/ardprobe/          命令行探测工具：列出认证类型，完成登录，把首帧保存为 PNG
```

### 线程模型

- 每个会话一个读 goroutine：负责解密记录、解码矩形、写入后台缓冲。每帧结束后交换缓冲，再调用 `win.Update(func(){ bitmap.Update(front) })`。
- 一个写 goroutine：输入事件经 channel 送来，由它统一加密发送，以保证 CBC 状态和发送序号串行。
- UI 线程只负责显示和采集输入，不做阻塞 IO。

### 坐标与缩放

`AppleDisplayLayout (0x451)` 同时给出两组尺寸：**points**（逻辑尺寸）和 **framebuffer 像素尺寸**（矩形坐标以它为准）。帧缓冲按像素尺寸分配。指针坐标的换算方式是：窗口坐标 → 按 Fit 规则去掉黑边 → 映射到帧缓冲像素坐标。如果用了 `SetServerScaling`，Mac 仍按缩放前的像素读取指针，所以要再除以生效中的缩放系数。

## 4. 阶段计划

每个阶段都有可以在真机上验证的验收标准。只有验收通过，才进入下一阶段。

### 第 0 阶段：环境与基线

- 准备一台有授权的目标 Mac，记录机型（Apple Silicon 还是 Intel）、macOS 版本、共享设置。
- 在 Mac 上**关闭**"VNC 显示程序可以使用密码控制屏幕"，只保留账户登录。
- 在 Windows 上用一个已知可用的客户端连上，建立基线。用 Wireshark 抓取 5900 端口流量备用。
- 升级 Go 到 1.27.3 及以上，创建 `go.mod`，接入 mygo `v1.0.0-beta.10`，确认 hello 示例能在 Windows 上运行。

**验收**：拿到服务端提供的认证类型列表（预期为 `30, 33, 36, 35`）和基线截图；mygo 空窗口能在 Windows 上启动。

**进度（2026-12-10）**：

- 已完成：mygo 空窗口在 Windows 上实测可打开、可关闭。
- 已完成：用 `ardprobe.exe` 探测目标 Mac，认证类型列表为 `30, 33, 36, 35`，与预期一致。没有出现 type 2，说明 Mac 上"VNC 密码"选项已关闭。
- 已确认（2026-12-11）：Mac 为 M3 芯片（Apple Silicon），系统 macOS 27。满足第 4 阶段的前提。
- 待补：用现成客户端建立的基线截图。

**第 1 阶段进度（2026-12-10）**：

- 已完成：版本握手、记录层、SRP-6a、认证类型 33。
- 真机验证：`ardprobe -user` 用 Mac 账户登录成功，服务端证明 M2 校验通过。这说明 RSA1 封装格式、SRP 公式（含空用户名的 x 和 M1）、M2 公式与真机一致。
- 已完成：ClientInit、扩展 ServerInit、明文 prelude、rekey、记录层、SetPixelFormat/SetEncodings、显示布局后 arming、Raw 与 zlib 解码。
- 真机验证：`ardprobe -snapshot` 拿到 1920×1080 的第一帧（Mac 锁屏界面），画面完整、颜色正确（红蓝通道未接反）。Mac 菜单栏显示"你的屏幕正在被观察"，是否已获得控制权要在输入步骤中确认。
- 已完成：键盘、鼠标（Apple 掩码）、滚轮（0x17）发送接口，`ardprobe -click` 点击并比较前后两帧。
- 真机验证（**第 1 阶段验收通过**）：
  - 解锁状态下点击苹果菜单（20,12），菜单弹出。
  - 锁屏状态下点击"?"按钮（1059,981），点击后 155021 个像素发生变化，区域为 (642,703)-(1268,1080)，正好在输入框和"?"一带。
- 未解释的现象，后续留意：
  - 同样在锁屏点击 (1059,981)，加诊断输出之前的那次运行只有菜单栏右上角 40 个像素变化。两次发出的字节完全相同，原因不明，可能与锁屏的状态或时机有关。
  - 编码 1100 回报的光标位置是 (0,0)，与点击坐标不符，所以不能用它判断指针事件是否到达 Mac。
  - 显示布局 flags 为 `0x5`（虚拟显示器、控制台）。实测资料里标准模式是 `0x4`，我们也没有发送 SetDisplayConfiguration。这台 MacBook Air 可能正处于合盖或外接显示状态，待确认。

### 第 1 阶段：协议核心（命令行，无 GUI）

1. `rfb` + `tools/ardprobe -list`：完成版本握手，读取并打印认证类型列表，然后断开。**这一步不发送任何凭据。**
2. `record`：处理 0x44f rekey，实现 AES-128-CBC 记录层，包括 SHA-1 校验、发送/接收序号，以及把记录体还原为连续字节流。
3. 认证，顺序与 Apple 自己的客户端一致：先 33（RSA1 + SRP，kind 2，iShareScreen 实测可用），再 36（直接 SRP），最后 30（DH，zDesk、Pomona、TigerVNC 实测可用）。客户端只尝试服务端列出的类型。33 和 36 共用 SRP 代码，SRP 要校验服务端的 M2。
4. `session`：ClientInit `0x81` → 扩展 ServerInit → 明文 prelude（见第 1 节）→ 读到 0x44f → 记录层内发 SetPixelFormat、SetEncodings → 收到 0x451 后 arming。这一阶段只声明能读取或能跳过的编码：Raw、zlib、ZRLE、光标、布局和元数据。
5. `tools/ardprobe`：完成登录，把首帧保存为 PNG，然后发送一次点击，再保存第二帧。

**单元测试**：

- SRP-6a 先用 RFC 5054 附录 B 的向量验证（注意 RFC 用的是 SHA-1 和 1024 位群，可用来验证公式实现），再用参数化测试覆盖 SHA-512 和 4096 位群的路径。
- 记录层用逆向文档附录 C 的 rekey 测试向量。
- 消息编解码用往返测试（编码后再解码，结果应与原值一致）。

**验收**：在目标 Mac 上用账户密码登录成功；首帧 PNG 内容正确；点击后第二帧能看到对应变化；密码错误时干净地断开，不会崩溃。

### 第 2 阶段：mygo GUI

- 连接页：主机、端口、用户名、密码，以及连接按钮和错误提示。
- 会话窗口：`ui.Image(bitmap)` 以 `Contain` 方式铺满窗口，挂 `Focusable().OnKey/OnKeyUp/OnPointer/OnScroll`。
- 远程光标：按 0x450 的缓存规则维护光标（STORE 和 SELECT），在本地指针位置绘制。
- 键位映射：Windows 的 Ctrl、Alt、Win 映射到 Mac 的 Cmd、Option、Control，提供可切换的预设。发送时 Option 用 `Meta_L/R`，Command 用 `Super_L/R`（见第 1 节）。Mac 不会自动重复按住的键，所以按键重复要发成"抬起 + 按下"。窗口失焦时发送所有修饰键的抬起事件，防止修饰键卡住。
- 鼠标：右键和中键的掩码位按 Apple 的定义发送；滚轮用 0x17 scroll-wheel 事件，一格约 40 点。
- 状态栏：分辨率、帧率、延迟、断开按钮。

**步骤拆分**：

1. 连接页 + 会话视图的实时画面（不含输入）。`internal/frames` 用三块缓冲（显示、pending、空闲）在读 goroutine 和主线程之间交接帧，避免改写已交给 `Bitmap.Update` 的像素。连接函数可注入，便于无窗口测试。
   - 真机验证（2026-12-10）：能连上，画面跟随 Mac 刷新，"断开"回到连接页，密码错误时显示"连接失败：认证被拒绝（结果码 6）……"。
2. 鼠标与滚轮：坐标换算（Contain 黑边、DIP 到帧缓冲像素）、Apple 按键掩码、0x17 滚轮。
   - 真机验证（2026-12-10）：点击位置准确（包括有黑边时），右键菜单、拖拽、框选、滚轮方向和速度都正常。
3. 键盘：键位映射、按键重复、失焦释放修饰键、中文输入。
   - 真机验证（2026-12-10）：按住重复、失焦与 Alt+Tab 后修饰键不卡、Tab 和方向键发给 Mac，都正常。
   - 问题：在 Mac 上切换不了输入法；Win 键和部分组合键被 Windows 截走（需要低级键盘钩子，原计划在第 3 阶段）。
   - 改用"Mac 键位"预设后，Control+Space 可以切换输入法；Caps Lock 切换输入法仍不行，原因待查。
   - 用户要求第二个预设按 Mac 键盘位置映射：左 Ctrl→Control，左 Win→Option，左 Alt→Command，右 Alt→Command，右 Ctrl→Option。
4. 远程光标（0x450 STORE/SELECT）和状态栏。
   - 状态栏显示帧率、TCP 往返时间和下行网速，三项可分别隐藏。三缓冲交接只复制变化的区域（显卡仍整张上传）。
   - 真机验证（2026-12-10）：远程光标、状态栏、只复制变化区域后的画面，都正常。**第 2 阶段验收通过。**

**验收**（在 Windows 上连接 Retina Mac）：

- 点击位置准确，误差不超过 1 个逻辑像素。
- 拖拽窗口、框选文本正常。
- 滚轮方向和速度正常。
- 用 Alt+Tab 切走再切回后，修饰键没有卡住。
- 能输入中英文和常见快捷键（Cmd+C/V/Tab/Space）。

### 第 3 阶段：体验完善

- 剪贴板文本双向同步：MiscStatus 2 → 0x0b 拉取 → 0x1f 内容；本地变化时发送 0x1f。
  - 已完成：同步文本和图片。Mac 的 PNG/TIFF 统一转 PNG；本地 PNG/位图以 PNG 发给 Mac；文件引用（访达复制的文件）不同步。Mac 剪贴板变化后立即写入本地；本地内容在会话开始和窗口重新激活时才推给 Mac，避免把在别处复制的内容发过去。用"上次同步的内容"（文本加图片哈希）防回环，比较文本时忽略 CRLF/LF 差异；任一边为空时不清空另一边，超过 1 MB 的文本、超过 15 MB 的图片或超过 16 MB 的整条剪贴板忽略。
  - 真机验证（2026-12-14）：图片双向（截图、Safari 拷贝图像的 TIFF、Windows 截图粘贴到 Mac 备忘录）和文本回归都正常。
  - 方向开关：顶栏"输入 > 剪贴板"可分别关闭"本机 → Mac"和"Mac → 本机"，默认都开，保存在配置里。关闭"Mac → 本机"时不再拉取也不写本地；关闭"本机 → Mac"时不推送，重新打开后等下一次会话开始或窗口激活再推。键位预设（`ctrlAsCommand`）也保存在配置里；保存的是"Ctrl→⌘"时，新会话不自动开启系统键，按保存的系统键开关设置。
  - 真机验证（2026-12-10）：中文、多行、双向复制粘贴和来回复制都正常。
- 缩放：标准模式不能改变 Mac 的分辨率，窗口缩放只做本地缩放。客户端是 1x 屏而 Mac 是 Retina 时，可以用 `SetServerScaling`（0x08）让 Mac 先缩小再编码，降低带宽。
  - 已完成：顶栏"缩放"菜单：100%（默认）/ 75% / 50% / 适应窗口，会话中可切换，断开重连后保持。适应窗口按画面元素尺寸 × 窗口 DPI（`GetDpiForWindow`）计算，封顶 100%，改窗口大小后防抖 500 ms。生效系数以 Mac 回的显示布局为准，指针和滚轮坐标在 session 里除以生效系数。
  - 真机验证（2026-12-11）：固定比例、适应窗口、点击位置、远程光标、断开重连和 Adaptive 配合都正常。
  - 已完成（2026-12-18，待真机验证）：画质第四项"虚拟显示器"（Adaptive + 虚拟显示器），照 zDesk 的非官方 `ard` + `virtual_display = true`。记录层建立后先发开场 0x1d（非 dynamic），再发 SetPixelFormat 和 Adaptive 的 SetEncodings；arm 仍走标准逻辑。第一个 0x451 后发 dynamic 0x1d（1x），之后按分辨率菜单（复用高性能的跟随窗口/固定分辨率和 `HPResolution`）再发，按上次发出的尺寸去重（`internal/remote` 的 `virtualDisplay`）。不发 SetServerScaling 和 SetDisplay，顶栏隐藏缩放和显示器菜单。Mac 不接受 0x1d 时报错断开。代价：会话期间 Mac 的物理屏被隐藏。
- 断线重连，连接配置持久化，可选把密码存入 Windows 凭据管理器。
  - 已完成（配置持久化）：连接页换成"保存的设备"网格（渐变卡片、搜索、"+"添加、双击连接；右键：连接、配置…、复制、删除…）。设备和全局偏好存在用户数据目录的 `profiles.json`（`internal/profiles`，原子写入，损坏时不覆盖）；勾选"保存密码"时密码存进系统凭据存储（`mygo.Secrets`，键 `profile:<id>`），配置文件里不写密码。每台设备记住画质和缩放，全局记住状态栏开关和系统键。
  - 真机验证（2026-12-11）：添加、连接、重启后保持、右键菜单、凭据管理器读写、搜索都正常。
  - 断线自动重连：用户决定不做（2026-12-11）。断线后回到设备页，双击卡片重连。
- Apple 静态图编码：0x3ea 和/或 0x3f3，用来降低带宽。实现后才在 SetEncodings 中声明。
  - 已完成：只做 0x3f3（Adaptive）。解码器 `internal/mvs` 移植自 zDesk 的 `decoder.rs`（MIT，见 `internal/mvs/LICENSE-zdesk`），12 个原测试全部移植。0x3ea 省得不多，Apple 也不声明，不做。
  - 连接页"画质"选项：无损（zlib，默认）/ Adaptive，连接前选择，会话中不切换。Adaptive 会话里 Raw/zlib 矩形和 0x3f3 瓦片共用解码器的帧缓冲；尺寸变化时保留量化表和缓存。
  - `ardprobe -adaptive` 可抓一帧 Adaptive 画面，快照后输出收到的字节数。
  - 真机验证（2026-12-10）：2560×1440 首帧 0.5 秒铺满，画面和颜色正常；界面里 Adaptive 使用正常。
- 系统级快捷键（Win 键、Alt+Tab）：mygo 拦截不到这些键。若有需要，评估用 `WH_KEYBOARD_LL` 低级键盘钩子（`golang.org/x/sys/windows`）实现，做成可选开关。
  - 已完成：`internal/winhook` 低级键盘钩子，顶栏"系统键"开关，默认关闭。只拦 Win、Alt+Tab、Alt+Esc、Ctrl+Esc，并且只在本窗口在前台、画面有焦点、会话进行中时拦截；拦下的键按当前修饰键预设发给 Mac。Ctrl+Alt+Del 拦不住。
  - 真机验证（2026-12-10）：正常。
  - 已完成：系统键转发增加 Alt+Space（"Mac 键位"下即 Cmd+Space）；切到"Mac 键位"预设时自动开启系统键转发，切回时恢复切换前的状态（期间手动改过则保留用户的选择）。
  - 真机验证（2026-12-11）：自动开启和 Alt+Space 都正常。
- 多显示器选择（SetDisplayMessage 0x0d）。
- 发布：`mygo build` 生成安装包，加上签名。

**验收**：在局域网内连续使用 1 小时，不断线、不泄漏内存；剪贴板同步正常；窗口缩放后画面清晰。

### 第 4 阶段：高性能模式评估（可选）

先评估、后决定，不预设一定要做。

1. 在目标 Windows 硬件上运行 iShareScreen，测量 HEVC 4:4:4 的硬解是否可用，以及延迟和帧率。
2. 如果可行：Go 实现 0x1c MediaStreamOptions、SRTP（AES-256-CM + HMAC-SHA1-80，确认 `pion/srtp` 是否支持，不支持就自己实现）、Apple 版 RFC 7798 解包，以及四条条带合并到同一个解码器。解码器通过 mygo `ffi` 绑定 FFmpeg（D3D11VA）。解出的 4:4:4 帧先转成 RGBA，再走 `Bitmap.Update`。
3. ~~不做音频~~（2026-12-11 改为要做，见下方 FFmpeg 自编译待办）。不引入 libfdk-aac（非自由许可）。0x1c 里的 audio 段是必填的，留空会被 Mac 拒绝（error type 2）。收到的 PT 101 音频包直接丢弃。~~在 field 4 填低码率让 Mac 不发音频~~：已被 zDesk 实测推翻（见下方评估）。

**前提**：被控端是 Apple Silicon 且系统为 macOS 14 及以上；UDP 5900/5901 可达。高性能模式不能走 SSH 隧道。

**验收**：在局域网内达到 1080p30 以上并可交互；协商失败时自动回退到标准模式。

**评估（2026-12-11）**：

- 解码，在目标 Windows（i5-10400，Intel UHD 630，FFmpeg 6.1.1）上离线测试，样片为 libx265 编出的 8-bit 4:4:4 Rext、开 WPP、无 B 帧：
  - **没有 HEVC 4:4:4 硬解**。D3D11VA 下 FFmpeg 悄悄回退到软解，输出格式为 `yuv444p`，不是 `d3d11`；QSV 直接解码失败。同一路径下 4:2:0 Main 能硬解（输出 `d3d11`）。
  - **软解足够快**。FFmpeg 原生 hevc 多线程解码：1080p 约 114 fps，1440p 约 180 fps（后者样片用 ultrafast 编码，更容易解）；1080p 单线程约 64 fps。实际码流的复杂度和 YUV→RGBA 转换的开销还要另算。
  - 另一条路：offer 里只给 H.264（123），Mac 就发 8-bit 4:2:0 High，UHD 630 能硬解。但文字边缘有色度损失，带宽是 HEVC 的 1–6 倍。
- 音频：889 文档实测，field 4 是载荷类型位图，不是码率，Mac 一律以 320 kbit/s 发 AAC-ELD。音频流一定会有。**而且音频流运行期间 Mac 本机会静音**（包括 AirPlay），这是高性能模式不可避免的副作用。
- SRTP：`pion/srtp` 有 `ProtectionProfileAes256CmHmacSha1_80`，不用自己写密码算法。
- 模式限制：
  - 高性能模式只在 Apple Silicon 的 Mac 上可用。
  - 它会用 `SetDisplayConfiguration`（0x1d）建虚拟显示器，并隐藏 Mac 的物理屏，不能共享物理屏。
  - Apple 查看器在高性能模式下没有回退到 RFB 像素的路径，回退要我们自己断开后用标准模式重连。
- 工作量：zDesk 的 `vnc_apple_media.rs` 约 250 KB，还没算 hevc/h264 辅助代码。要做的有：
  - 0x1d 虚拟显示器，两阶段配置。
  - offer：bplist 包着 deflate 后的 AVConference protobuf，需要照 zDesk 逐字段重建。
  - message 1/2/3 和 liveness 超时。
  - SRTP/SRTCP。
  - RTCP：RR、每 50 ms 一次 `RCTL`、逐帧 ACK、PLI。
  - Apple 版 RFC 7798 拆包（DONL 布局与 RFC 不同）。
  - 四条条带按解码顺序合并到同一个解码器，或者只要 1 个 tile。
  - FFmpeg 通过 mygo `ffi` 加载（要随程序带 FFmpeg DLL，体积几十 MB）。
  - 4:4:4 转 RGBA。
- 前提：Mac 为 M3、macOS 27，满足。
- 结论：技术上可行，要走软解，但工作量远大于第 1–3 阶段的总和。和已在用的 Adaptive 相比，收益主要是动态画面的帧率和画质。要不要做由用户决定。
- iShareScreen 实测（2026-12-11，M3、macOS 27）：认证和 0x1c 协商都成功，Mac 回了 1920×1080 的编码画布，但 UDP 5901 上收不到任何视频包，重连 3 次都一样。放行防火墙后仍然如此。
  - 原因：Windows 是通过 EasyTier 的**子网代理**访问 Mac 的，Mac 本身不是 EasyTier 节点。Mac 会主动往对端地址的 5900/5901 端口发 UDP，但它看到的对端是代理节点（源地址被改写过），这些包停在代理节点，不会被转回 Windows。标准模式只用 Windows 主动建立的 TCP 连接，所以不受影响。
  - 要让高性能模式可用，Mac 必须自己加入 EasyTier，客户端连 Mac 的虚拟 IP。即使这样，隧道 MTU 是 1340，Mac 每帧会成批发 UDP，能否不丢包还要实测。
- 复测：Mac 加入 EasyTier，客户端改连 Mac 的虚拟 IP。
  - 链路：ping 不丢包；RTT 最小 6 ms，平均 69 ms，最大 1463 ms；不分片的包最大 1312 字节。
  - 用 `nc -u` 从 Mac 往 Windows 的 UDP 5901 发测试包，3 个全部收到，说明网络和防火墙都没有拦。
  - iss 仍然是 0 个视频包，重连 3 次都一样。试过：把"屏幕共享"关掉再打开；"屏幕共享"和"远程管理"各开一次。
  - 判断：Mac 端答应了 0x1c，但没有开始发媒体流，或者发了却没走 EasyTier 网卡。~~最可能的原因是 macOS 27 改了协议~~：不成立。iShareScreen 的 PR #27（macOS 27，M1）和 #31（macOS 27.2）都写明在 macOS 27 上实测可用。两个项目的 issue 里也没找到"协商成功但收不到视频包"的报告。
  - "媒体流绑在物理网卡上"的猜测也不成立。在 Mac 上用 `tcpdump` 抓包，Mac 确实在发视频：从 EasyTier 网卡 `utun6` 发往 Windows 的虚拟 IP 5901，每帧 5 个包，每个约 1170–1190 字节。
  - 链路容量：从 Mac 往 Windows 5901 发 100–1280 字节的测试包，以及每帧 5 个、每个 1180 字节、共 30 帧的模拟视频。两轮里第一轮的模拟视频 150 个包全丢，第二轮 150 个全部收到。说明隧道能送达这种包，但偶尔会整段断流。
  - Windows 本机：iss 运行期间只有它一个进程绑着 UDP 5900/5901，防火墙没有拦 python 的规则。
  - 没查清的地方：Mac 在发、隧道能送、端口没被抢，但 iss 一个视频包都没收到。可能是 iss 每轮只等约 2 秒就断开重连，正好撞上隧道断流，或者 Mac 发包的时候 iss 处在两轮之间。要坐实，得在 Windows 上用 `pktmon` 和 Mac 的 `tcpdump` 同时抓包对比。没有继续做。
- **决定（2026-12-11）：第 4 阶段暂不做。**
  - 链路不稳：ping 最高 1.4 秒，偶尔整段丢包。高性能模式丢了包不重传，体验不会好。
  - 工作量大于第 1–3 阶段之和，连接期间 Mac 本机会静音。
  - 标准模式加 Adaptive 在现在的网络上已经稳定可用。
  - 以后换到 Mac 和 Windows 能直连的网络（同一个局域网，或者稳定的 P2P 直连），再用 iShareScreen 复测，重新评估。
- **zDesk 实测（2026-12-11，v0.0.547，Windows 上运行 `zdesk tui`，浏览器显示）：高性能模式在 EasyTier 上可以正常使用。**
  - 连 Mac 的局域网地址（子网代理）时报 "nothing reached UDP 5901"。pktmon 抓包显示只有 Windows 发出的 22 字节 RTCP，没有 Mac 发来的包，和 iss 第一次的情况一样。
  - 改连 Mac 的虚拟 IP 后出了画面，能正常使用。
  - 由此推断：EasyTier 直连这条路能承载媒体流，iss 收不到包是 iss 自己的问题，"链路不稳所以不做"的理由不成立。
  - 前提条件更新：Mac 必须是 EasyTier 节点，客户端必须连 Mac 的虚拟 IP，不能走子网代理。
  - 上面"暂不做"的决定需要按 zDesk 的使用体验重新评估。
- **决定（2026-12-11）：用户试用 zDesk 后决定做原型。** 范围：一块虚拟显示器、整屏单 tile。暂不做四条带、两块屏、跟随窗口缩放和 FFmpeg DLL 打包。
- 原型进度：
  - 第 1 步（61dd0ca）：`internal/hpmedia` 构造 0x1c offer、解析 1010 回复。音视频 offer blob 和 Apple 协商器的抓包逐字节一致。
  - 第 2a 步（dc525a0）：SRTP/SRTCP。接收用 `pion/srtp` v3.1.3，另按 SSRC 拒收乱序到达的旧包。发送 SRTCP 时 pion 的索引从 1 开始，和 Mac 不符，改用标准库 AES-CTR 加 HMAC-SHA1。两者都与 zDesk 独立实现的测试向量一致。
  - 第 2b 步（6dc21af）：会话的高性能模式。依次发 0x1d 开场虚拟显示器、把 1010 放在首位的 SetEncodings；每次收到布局时先发 SetPixelFormat，再 arm 1 像素，间隔 1 s；RFB 画面矩形按长度跳过。另加 `ardprobe -hp`：布局和端口公告都到齐后，先绑 UDP 再发一个 offer，每秒发 SRTCP RR，首包前每 500 ms 发 PLI。
  - **第 2 步真机验收通过（2026-12-11，H.264，连 Mac 的 EasyTier 虚拟 IP）**：
    - 虚拟显示器布局 3840×2160。message 1 公告的端口是 5900/5901。Mac 接受了 offer。
    - 首个视频 RTP 在发出 offer 后 219 ms 到达，PT 123。
    - 视频 31 个包、音频 5 个包全部通过 SRTP 认证，0 失败。
  - 第 3 步（cdeef9d）：H.264 单 tile 拆包。处理 FU-A、STAP-A、单 NAL，以及类型 18 里 avcC 带的参数集。SPS 改写成 `max_num_reorder_frames = 0`。丢包后丢弃到下一个 IDR 并发 PLI。`ardprobe -hp-dump` 把收到的帧写成 Annex B 文件。
  - **第 3 步真机验收通过（2026-12-11）**：dump 出的码流用 FFmpeg 命令行能解开，第一帧和最后一帧的画面都正常。
  - 第 4 步的解码器：用户选定 FFmpeg **LGPL 共享库**（DLL 放在 ard.exe 旁边），不用 Windows Media Foundation。原因是以后的 HEVC 4:4:4 也走这条路。绑定代码放在 `internal/` 之外，因为 `internal/` 不能依赖 mygo。启动时检查 FFmpeg 的大版本，用 `sws_scale` 转 RGBA，色彩范围和矩阵要明确指定。
  - 第 4 步拆分：
    - 4a：FFmpeg 绑定，离线用 dump 文件解出 png，和 FFmpeg 命令行的结果比对。
    - 4b：接进 UI，解码放在单独的 goroutine，落后时丢帧。
    - 4c：协商出第一个应答后发 dynamic 0x1d 降分辨率，默认 3840×2160 太大。
    - 另外要查 RTCP 计数为 0 的原因，并确认两条腿都有保活，否则 Mac 约 48 s 后断流。
  - **RTCP 与保活真机验证通过（2026-12-11，75 s 长探测）**：
    - 之前计数为 0，是因为探测收满 30 个视频包就结束了，只跑了约 0.3 s，赶不上 Mac 每秒一个的发送者报告。代码没有问题。
    - 两条腿各收到 72 个 SRTCP SR，全部通过认证。音频 RTP 7270 个，约每秒 97 个，流一直持续到 75 s，越过了 48 s 的超时。说明我们每秒一个的 RR 足够保活。
    - 视频：首帧 3840×2160，`avc1.640034`，IDR 约 169 KB。75 s 内拼出 293 帧，丢包 26 次。每次丢包都要丢到下一个 IDR，而 Mac 对单 tile 的关键帧请求最少间隔 1 s。4K 的 IDR 包多，更容易丢。4c 降分辨率后要再看丢包次数，必要时做 ReferenceAck + refresh 恢复，不用每次都等 IDR。
  - **4b 真机出画面（2026-12-11）**：
    - 设备画质新增“高性能”三选一，媒体流在 `internal/hpstream`，解码 goroutine 只把最新一帧交给主线程。
    - 顶栏下有一行 `HP：` 诊断计数，显示协商阶段、视频和音频包数、认证失败数、帧数、丢包和解码情况。
    - 第一次黑屏的原因：设备主机填的不是 Mac 的 EasyTier 虚拟 IP。RFB 能连上，Mac 也应答了 offer，但 UDP 一个都没到。主机必须填 EasyTier 地址。
    - 待做：offer 发出后几秒内一个 UDP 包都没收到时，直接提示可能的原因，不要只黑屏。
    - 高性能会话暂时隐藏缩放和显示器按钮，留到 4c。
    - 之后补了提示（ee5acc2）：offer 发出 5 秒后两条腿都没收到 UDP，就在诊断行下方列出排查项（主机地址、防火墙）。
  - **4c 第 1 步真机通过（2026-12-11，26d9e18）**：
    - 首个应答后发一次动态 0x1d（`display_flags=1`、`display_type=4`），请求 1920×1080。Mac 回新布局后，用同一组密钥和 SSRC 按布局尺寸重发 0x1c。端口和 RR 保活不中断。
    - 真机上布局降到 1920×1080，画面持续，鼠标正常。
    - PLI 的 media SSRC 改为最近一个视频 RTP 的 SSRC；高性能会话的鼠标坐标按 Mac 最近一次布局换算。
    - 分辨率跟随窗口：画面元素尺寸变化后防抖 800 ms，按 元素尺寸×DPI（对齐 8，640×480–3840×2160）再发动态 0x1d；按上次请求的尺寸去重（Mac 可能截小）。真机通过。
    - 待做：高性能会话的显示器按钮（切换后是否要重新 offer 未验证），2x（像素≠点）时的指针坐标单位。
  - 4a 起先用 BtbN 的 FFmpeg n8.1.4 lgpl-shared 构建（avutil-60、swresample-6、swscale-9、avcodec-62），四个 DLL 共约 110 MB，其中 avcodec 占 93 MB。
  - **自编译 FFmpeg（2026-12-11 编译通过，待真机验证）。** 用户要求包含音频、HEVC 和硬件解码。
    - 脚本 `tools/ffmpeg/build.sh`（`make ffmpeg`）：源码 8.1.4（`https://ffmpeg.org/releases/ffmpeg-8.1.4.tar.xz`，sha256 写在脚本里，需先放到 `build/ffmpeg-dl/`），脚本不联网。主版本和 BtbN 构建相同，绑定代码不用改。
    - 本机没装工具链时用 podman 的 `archlinux` 容器编译：容器内 `pacman -S gcc mingw-w64-gcc nasm make diffutils`（configure 需要本机 gcc），挂载仓库后运行脚本。
    - `--disable-everything` 后只开：h264、hevc、aac 的 decoder 和 parser；`d3d11va`、`dxva2` 以及 `h264/hevc` 的 `d3d11va`、`d3d11va2`、`dxva2` hwaccel（走 hw_device_ctx 时用的是 `*_d3d11va2`）。库只有 avcodec、avutil、swscale、swresample。
    - `--disable-autodetect` 会关掉 w32threads，必须显式 `--enable-w32threads`。mingw-w64 gcc 是 posix 线程模型，会隐式依赖 `libwinpthread-1.dll`，用 `--extra-libs=-l:libwinpthread.a` 静态链接；libgcc 用 `-static-libgcc`。
    - 不开 `--enable-gpl`、`--enable-version3`，许可证 LGPL 2.1+。分发包 `build/ffmpeg-dist/` 附 `COPYING.LGPLv2.1`、`COPYING.MinGW-w64-runtime.txt`（winpthreads）和 `FFMPEG-BUILD.txt`（源码地址、sha256、编译器、configure 参数）。
    - 结果：四个 DLL 共 7.5 MB（avcodec 4.2 MB），只依赖系统 DLL 和彼此；`decode.test.exe` 的 H.264 和 AAC 测试在新 DLL 上通过。高性能会话默认用 D3D11VA 硬解（`decode.NewH264HW`）；设备创建失败或驱动不支持时回落软解，诊断行显示“解码 d3d11va/nv12”或“解码 软件/…”。Windows 上硬解与软解的参考图差异相同（最大差 1）。真机诊断行显示“解码 d3d11va/nv12”（已通过）。UHD 630 上 4:2:0 能硬解，4:4:4 仍走软解。
    - 高性能画面：D3D11VA 帧读回后保持 NV12，软解的 yuv420p/yuvj420p 保持 I420。解码器将平面复制到三块轮换的 Go 缓冲之一，主线程用 `Bitmap.UpdateYUV` 显示，GPU 采样时转色。其它格式或无效平面布局仍用 swscale 转 RGBA。这省去了支持格式的 CPU 色彩转换，不是 GPU 纹理零拷贝。
    - 音频（真机通过，声音正常）：RTP 负载是裸 AAC-ELD 访问单元（无 AU-header，zDesk 实测），ASC `F8 E6 50 00`（48 kHz 立体声 480 采样/帧，无 SBR）。BtbN 构建的原生 aac 解码器能按此 ASC 打开。播放用 winmm waveOut（8×20 ms 块，预缓冲 60 ms，超过 200 ms 丢最旧的追帧，欠载不补静音）。音画同步不做。离线工具：`ardprobe -hp-audio-dump` 抓包、`aacstat` 统计解码结果。
  - **HEVC（2026-12-18 开始）。** 请求 tilesPerFrame=1：offer 同时给 H.264 和 HEVC，Mac 回 HEVC 4:4:4，一路 SSRC，每幅图是整个显示器，不用拼条（zDesk 的 `Choices::whole`）。用户选定在设备配置里加编码下拉（H.264 / HEVC），按设备保存。
    - 第 1 步（真机通过，2026-12-18）：`hpmedia.HEVCDepacketizer`（RFC 7798 单 NAL、AP、FU，无 DON；丢包后丢到 IRAP 或参数集并发 PLI，不做 refresh）和 `HEVCSize`；`ardprobe -hp -hp-codec hevc -hp-dump` 写 Annex B 文件，用 FFmpeg 命令行验证。
    - 第 2 步（fa22e7d）：`decode.Video`（原 `H264`）加 `NewHEVC`/`NewHEVCHW`，`SplitHEVCAccessUnits`，`h264png -codec hevc`。Windows 上 zDesk 的两段 4:4:4 样片解码通过；D3D11VA 设备能建，但 4:4:4 回落软解（`yuv444p`，经 swscale 转 RGBA，不走 YUV 直通）。没有和 FFmpeg 命令行做像素比对。
    - 第 3 步（真机通过，2026-12-18）：`Profile.HEVC`、`session.Options.HEVC`、`hpstream.Config.HEVC`（零值 H.264），按它选 offer、拆包器和关键帧判断（HEVC 认 IRAP 16–23）。设备配置在画质为高性能时显示"编码"（H.264 / HEVC），诊断行 `HP：` 后显示编码。

## 5. 风险

| 风险 | 影响 | 应对 |
|---|---|---|
| 协议是逆向得到的，macOS 更新后可能改变 | 连接失败 | 记录每个已验证的 macOS 版本；矩形编码和元数据能确定长度的才跳过，未知消息类型直接断开并记录日志；保留抓包回放测试 |
| Type 30 的细节在各来源之间矛盾 | 该认证分支可能无法实现 | 优先实现 33/36；30 只作兼容兜底，默认不选，防止降级攻击 |
| mygo 仍是 beta | API 可能变化 | 固定版本；UI 层和协议层解耦，协议层不依赖 mygo |
| `Bitmap.Update` 整帧上传，4K 下带宽大 | 帧率低 | 先实测；必要时降低分辨率，或研究按区域更新 |
| mygo 无法拦截系统快捷键 | Cmd+Tab 这类操作无法传到 Mac | 第 3 阶段用可选的低级键盘钩子 |
| 5900 端口暴露到公网 | 安全风险（如 CVE-2026-65400） | 文档中要求经 VPN 或 Tailscale 访问；不在公网直连 |
| 误用 AGPL 代码 | 许可污染 | 只参考协议文档，代码审查时检查 |

## 6. 待确认问题

- 目标 Mac 的机型和 macOS 版本？是否需要支持 Intel Mac？
- 使用场景是局域网，还是经 Tailscale 或 VPN？
- ~~是否需要高性能模式？~~ 已评估，暂不做（见第 4 阶段）。
- 是否需要多显示器、文件传输？

## 7. 参考资料

- [zDesk：Apple RFB 003.889, as measured](https://github.com/andrewtheguy/zdesk/blob/cc4ef5ea21d260957164be9f0ce83790fd3b357e/docs/apple-vnc-889.md)（MIT）
- [Pomona：protocol.md](https://github.com/dehesselle/pomona/blob/e9ce05b1715d2b69fb39b66da2ac8c07e40e17eb/docs/protocol.md)（MIT）
- [iShareScreen：Apple VNC High-Performance Extension（逆向协议文档）](https://github.com/renegadelink/isharescreen/blob/9ab40d3a3151524f954cff9d6239d891197c1705/docs/apple_vnc_rfc.md)
- [iShareScreen README](https://github.com/renegadelink/isharescreen/blob/9ab40d3a3151524f954cff9d6239d891197c1705/README.md)
- [Pippin（Rust Linux 客户端）](https://github.com/jonesy827/pippin)
- [mygo](https://github.com/egoist/mygo)、[mygo UI 文档](https://mygo.egoist.dev/docs/ui)
- [RFC 6143（RFB）](https://www.rfc-editor.org/rfc/rfc6143)、[RFC 5054（SRP）](https://www.rfc-editor.org/rfc/rfc5054)、[RFC 3711（SRTP）](https://www.rfc-editor.org/rfc/rfc3711)、[RFC 7798（HEVC RTP）](https://www.rfc-editor.org/rfc/rfc7798)
- [Apple：在远程桌面中加密网络数据](https://support.apple.com/zh-cn/guide/remote-desktop/apdfe8e386b/3.9.6)
