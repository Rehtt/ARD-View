# ARD Viewer

[English](README.md) | [简体中文](README.zh-CN.md) | 繁體中文

ARD Viewer 是執行在 Windows 上的 Apple 螢幕共享用戶端。它連接已開啟「螢幕共享」的 Mac，用 Mac 帳號登入後顯示遠端桌面，並支援鍵盤、滑鼠和文字、圖片剪貼簿。

專案使用 Go 撰寫，介面基於 [mygo](https://github.com/egoist/mygo) 原生 UI，不依賴 WebView，也不需要 cgo。

> 狀態：早期版本。通訊協定實作來自社群逆向資料，不是 Apple 官方規格。目前只在 Apple Silicon（M3）、macOS 27 的 Mac 上實測過，其他機型和系統版本未驗證。

## 功能

連線時在「畫質」中選擇以下四種方式之一：

- **無損**（預設）：標準模式，走 TCP 5900，畫面用 zlib 無損編碼。
- **Adaptive**：標準模式，畫面用 Apple 的 0x3f3 有損圖塊編碼，頻寬更低。
- **虛擬顯示器**（實驗性）：Adaptive 畫面跑在 Mac 新建的虛擬顯示器上，遠端解析度可以跟隨視窗大小，也可以固定。工作階段期間 Mac 的實體螢幕會被隱藏。需要 Mac 支援虛擬顯示器（Apple Silicon）；這是非官方組合，只有 zDesk 在 macOS 26 上測過。
- **高效能**（實驗性）：Mac 透過 UDP/SRTP 推送 H.264 或 HEVC 影片和 AAC-ELD 音訊。編碼在裝置設定裡選：H.264 是 4:2:0，顯示卡硬體解碼；HEVC 是 4:4:4，文字更清楚、頻寬更小，但多數顯示卡不能硬體解碼 4:4:4，會用 CPU 軟體解碼。
  - 影片預設用 D3D11VA 硬體解碼，硬體解碼無法使用時回退到軟體解碼。
  - 有聲音，用 waveOut 播放。
  - 遠端解析度可以跟隨視窗大小，也可以固定。
  - 需要 FFmpeg DLL，Release 壓縮檔已附帶。

標準模式的功能：

- 遠端畫面顯示，鍵盤、滑鼠、滾輪輸入。
- 文字和圖片剪貼簿雙向同步（Mac 的 PNG/TIFF 統一轉為 PNG，本機 PNG/點陣圖以 PNG 傳給 Mac；文字超過 1 MB、圖片超過 15 MB 或整筆剪貼簿超過 16 MB 時忽略；不同步檔案參照）。可在「輸入 > 剪貼簿」裡分別關閉本機 → Mac、Mac → 本機。
- 縮放：100%、75%、50% 或符合視窗。縮小時由 Mac 先縮小再編碼，節省頻寬。虛擬顯示器模式改用解析度，沒有縮放。
- 多顯示器：在「顯示器」選單中切換要看的螢幕，或顯示全部顯示器。虛擬顯示器模式下無法使用。

兩種模式都支援：

- 修飾鍵預設：可在 PC 鍵位和 Mac 鍵位之間切換。輸入設定和鍵位預設會儲存。
- 系統鍵轉送：可選擇把 Win、Alt+Tab、Alt+Esc、Ctrl+Esc、Alt+Space 傳給 Mac。這項功能用低階鍵盤攔截（hook）實作，預設關閉。Ctrl+Alt+Del 無法攔截。
- 狀態列：可顯示影格率、延遲、網路速度、時間長度和記憶體。
- 每台裝置可設定以一般視窗、視窗全螢幕或全螢幕開啟工作階段。視窗大小可選擇固定大小、記住上次的大小和位置或最大化。從系統匣連線時也會套用這些設定。
- 裝置管理：儲存裝置清單，支援搜尋。勾選「儲存密碼」後，密碼存入 Windows 認證管理員，不寫入設定檔。每台裝置單獨記住畫質、縮放，高效能的編碼，以及高效能和虛擬顯示器的解析度。裝置設定裡畫質選項懸停時顯示各模式說明。
- 多語言：介面支援英語、簡體中文、繁體中文，可在主畫面的「設定」中切換，預設跟隨系統。

## 使用前提

- Windows，amd64。
- 在 Mac 的「系統設定 → 一般 → 共享」中開啟「螢幕共享」或「遠端管理」。
- 在「遠端管理」的存取清單中加入要登入的帳號，並至少授予「觀察」和「控制」權限。密碼錯誤和帳號沒有權限時，Mac 傳回的結果相同，登入失敗時請兩者都檢查。
- 網路：標準模式需要能連到 Mac 的 TCP 5900。高效能模式還要求 Windows 防火牆放行連入的 UDP 5900–5901。經虛擬網路連線時，主機位址要填 Mac 在虛擬網路中的位址。
- 安全：建議經 VPN 或 Tailscale 等虛擬網路存取，**不要把 5900 連接埠直接暴露到公開網路**。

## 下載與執行

從 [Releases](https://github.com/Rehtt/ard-view/releases) 下載 `ARD-Viewer-<版本>-windows-amd64.zip`，解壓縮後執行 `ARD Viewer.exe`。壓縮檔已包含高效能模式需要的 FFmpeg DLL 和授權文字。

也可以用 [Scoop](https://scoop.sh/) 安裝：

```powershell
scoop bucket add scoop-rehtt https://github.com/Rehtt/scoop-rehtt.git
scoop install scoop-rehtt/ard-view
```

自行從原始碼建置時，標準模式只需要 `ard.exe` 一個檔案。要使用高效能模式，還需要把以下 FFmpeg 共享程式庫放到 exe 所在目錄：

- `avutil-60.dll`
- `swresample-6.dll`
- `swscale-9.dll`
- `avcodec-62.dll`

可以使用本倉庫的自行編譯指令碼產生（見下文），也可以使用 BtbN 發布的 FFmpeg 8.1 `lgpl-shared` 建置。

## 從原始碼建置

需要 Go 1.27.3 或更高版本。mygo 的命令列工具已在 `go.mod` 中用 `tool` 指令宣告，透過 `go tool mygo` 呼叫，不需要另外安裝。`make lint` 還需要安裝 [golangci-lint](https://golangci-lint.run/)。

```sh
git clone https://github.com/Rehtt/ard-view.git
cd ard-view

make test            # 執行全部測試，不開啟視窗
make lint            # go vet 和 golangci-lint
make build-windows   # 產生 build/ard.exe（停用 cgo，視窗子系統）
make package         # 用 mygo build 打包到 build/package/windows-amd64/
```

可以在 WSL 或 Linux 上交叉編譯 Windows 版本，不需要 Windows 開發環境。`make package` 會把 `resources/windows-amd64/` 中的檔案複製到 exe 旁邊。把 `build/ffmpeg-dist/` 的內容複製到這個目錄後再打包，得到的結果與 Release 相同。

### 自行編譯 FFmpeg（選用）

`make ffmpeg` 使用 mingw-w64 交叉編譯精簡版 FFmpeg 8.1.4，只包含 H.264、HEVC、AAC 解碼以及 D3D11VA/DXVA2 硬體解碼，授權為 LGPL 2.1+。

```sh
sudo pacman -S --needed gcc mingw-w64-gcc nasm make diffutils   # Arch 範例
mkdir -p build/ffmpeg-dl
curl -fL -o build/ffmpeg-dl/ffmpeg-8.1.4.tar.xz https://ffmpeg.org/releases/ffmpeg-8.1.4.tar.xz
make ffmpeg
```

指令碼會驗證 tarball 的 SHA-256，編譯後把 DLL 和授權檔案放到 `build/ffmpeg-dist/`。

### 發布

推送以 `v` 開頭的註解 tag 會觸發 `.github/workflows/release.yml`：編譯 FFmpeg DLL，執行測試，用 `mygo build` 打包 Windows 版本，並建立 GitHub Release。Release 標題取自 tag 訊息的第一行，內文取其餘部分。帶 `-` 的版本號（如 `v0.2.0-beta.1`）會標記為預先發行版本。

```sh
git tag -a v0.1.0 -F release-notes.md   # 第一行是標題，空一行後是內文
git push origin v0.1.0
```

輕量 tag（`git tag v0.1.0`）沒有訊息，workflow 會直接失敗。

## 目錄結構

```
cmd/ard/          應用程式進入點
ui/               mygo 檢視和無視窗測試
internal/         通訊協定與工作階段實作（不依賴 mygo）
  remote/         建立 TCP 連線並完成驗證
  rfb/            RFB 版本交握和訊息讀寫
  auth/           Apple 驗證（類型 33、36 的 SRP-6a 和 RSA1 封裝）
  record/         AES-128-CBC 記錄層
  session/        工作階段流程
  mvs/            Adaptive（0x3f3）圖塊解碼
  hpmedia/        高效能模式：offer/應答、SRTP、H.264 和 HEVC 解封包
  hpstream/       高效能模式：UDP 收發
  frames/         讀取 goroutine 與 UI 執行緒之間交接畫面影格
  audioout/       音訊輸出
  input/          鍵位對應與座標換算
  profiles/       裝置設定持久化
  winhook/        Windows 低階鍵盤攔截（hook）
  tcpinfo/        讀取 TCP 延遲
decode/           透過 FFmpeg 解碼 H.264、HEVC 與 AAC
tools/            獨立命令列工具
  ardprobe/       通訊協定探測：列出驗證類型、登入、儲存首個影格
  ffmpeg/         FFmpeg 自行編譯指令碼
  h264png/        離線把 H.264 或 HEVC 位元串流的指定影格解成 PNG
  aacstat/        離線統計音訊 dump 的解碼結果
  genicon/        產生應用程式圖示
resources/        隨應用程式打包的資源
PROJECT.md        技術選型、架構和階段計畫
```

`internal/` 不依賴 mygo。`ui/` 只負責顯示和擷取輸入。

## 通訊協定資料與授權

通訊協定細節參考了以下社群資料，實作時以目標 Mac 的實測結果為準：

- [zDesk](https://github.com/andrewtheguy/zdesk)（MIT）：標準模式通訊協定文件，並移植了部分程式碼。`internal/mvs/`、`internal/hpmedia/` 中的移植程式碼附有 `LICENSE-zdesk`。
- [Pomona](https://github.com/dehesselle/pomona)（MIT）：標準模式通訊協定文件。
- [iShareScreen](https://github.com/renegadelink/isharescreen)（AGPL-3.0）：只作為通訊協定資料參考，沒有複製其程式碼。

## 授權

本專案以 [MIT 授權](LICENSE) 發布。

第三方元件：

- [mygo](https://github.com/egoist/mygo)、[pion/rtp](https://github.com/pion/rtp)、[pion/srtp](https://github.com/pion/srtp)：MIT。
- `golang.org/x/sys`、`golang.org/x/term`：BSD-3-Clause。
- FFmpeg：LGPL 2.1+。程式只在執行時期動態載入 DLL，不靜態連結。編譯時關閉了 GPL、version3 和 nonfree 選項。Release 壓縮檔附帶 `COPYING.LGPLv2.1` 和 `FFMPEG-BUILD.txt`，後者記錄了原始碼位址、SHA-256 和 configure 參數。
- mingw-w64 winpthreads：靜態連結進 FFmpeg DLL，壓縮檔附帶其授權 `COPYING.MinGW-w64-runtime.txt`。
