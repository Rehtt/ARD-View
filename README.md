# ARD Viewer

English | [简体中文](README.zh-CN.md) | [繁體中文](README.zh-TW.md)

ARD Viewer is an Apple Screen Sharing client for Windows. It connects to a Mac with Screen Sharing turned on, signs in with a Mac account, shows the remote desktop, and supports keyboard, mouse, and text and image clipboard.

It is written in Go. The UI is built on [mygo](https://github.com/egoist/mygo) native UI, with no WebView and no cgo.

> Status: early release. The protocol implementation is based on community reverse-engineering notes and is not an official Apple specification. It has only been tested on an Apple Silicon (M3) Mac running macOS 27. Other models and system versions are unverified.

## Features

When connecting, pick one of the following four modes under "Quality":

- **Lossless** (default): standard mode over TCP 5900, with lossless zlib encoding of the screen.
- **Adaptive**: standard mode, with Apple's lossy 0x3f3 tile encoding for lower bandwidth.
- **Virtual display** (experimental): Adaptive on a virtual display the Mac creates, so the remote resolution can follow the window size or be fixed. The Mac's physical screens are hidden during the session. Requires a Mac that supports virtual displays (Apple Silicon); unofficial combination, tested only by zDesk on macOS 26.
- **High performance** (experimental): the Mac pushes H.264 or HEVC video and AAC-ELD audio over UDP/SRTP. The codec is chosen in the device settings: H.264 is 4:2:0 and hardware-decoded; HEVC is 4:4:4, with sharper text and less bandwidth, but most GPUs cannot decode 4:4:4, so it falls back to CPU decoding.
  - Video uses D3D11VA hardware decoding by default and falls back to software decoding when hardware decoding is unavailable.
  - Audio is supported and played through waveOut.
  - The remote resolution can follow the window size or be fixed.
  - Requires the FFmpeg DLLs, which are already included in the Release archive.

Standard mode features:

- Remote screen display, with keyboard, mouse, and scroll wheel input.
- Two-way text and image clipboard sync (PNG/TIFF from the Mac is converted to PNG; local PNG/bitmap is sent to the Mac as PNG; text over 1 MB, images over 15 MB, or a whole clipboard over 16 MB is ignored; file references are not synced). Under "Input > Clipboard" you can turn off This PC → Mac and Mac → This PC separately.
- Scale: 100%, 75%, 50%, or fit window. When scaled down, the Mac shrinks the image before encoding to save bandwidth. Virtual display mode uses resolution instead and has no scaling.
- Multiple displays: switch the screen to view in the "Display" menu, or show all displays. Not available in virtual display mode.

Both modes support:

- Modifier key presets: switch between PC keys and Mac keys. Input settings and key presets are saved.
- System key forwarding: optionally send Win, Alt+Tab, Alt+Esc, Ctrl+Esc, and Alt+Space to the Mac. This uses a low-level keyboard hook and is off by default. Ctrl+Alt+Del cannot be intercepted.
- Status bar: can show frame rate, latency, network speed, duration, and memory.
- Session windows open in normal, windowed fullscreen, or full screen mode per device. Choose a fixed size, remember the last size and position, or start maximized. Tray connections use the same settings.
- Device management: keeps a device list with search. When "Save password" is checked, the password is stored in Windows Credential Manager and not written to the configuration file. Quality, scale, the high performance codec, and the resolution for high performance and virtual display are remembered per device. Hovering over a quality option in the device settings shows what the mode does.
- Multiple languages: the UI supports English, Simplified Chinese, and Traditional Chinese. Switch in "Settings" on the main screen; the default follows the system.

## Requirements

- Windows, amd64.
- On the Mac, turn on "Screen Sharing" or "Remote Management" under "System Settings → General → Sharing".
- Add the account you want to sign in with to the access list of "Remote Management", and grant at least the "Observe" and "Control" permissions. The Mac returns the same result for a wrong password and for an account without permission, so check both when sign-in fails.
- Network: standard mode needs to reach TCP 5900 on the Mac. High performance mode also needs the Windows firewall to allow inbound UDP 5900–5901. When connecting over a virtual network, enter the Mac's address on that virtual network as the host address.
- Security: access the Mac through a VPN or a virtual network such as Tailscale, and **do not expose port 5900 directly to the public internet**.

## Download and run

Download `ARD-Viewer-<version>-windows-amd64.zip` from [Releases](https://github.com/Rehtt/ard-view/releases), extract it, and run `ARD Viewer.exe`. The archive already includes the FFmpeg DLLs needed for high performance mode and the license texts.

You can also install it with [Scoop](https://scoop.sh/):

```powershell
scoop bucket add scoop-rehtt https://github.com/Rehtt/scoop-rehtt.git
scoop install scoop-rehtt/ard-view
```

When building from source, standard mode needs only the single file `ard.exe`. To use high performance mode, also put the following FFmpeg shared libraries in the same directory as the exe:

- `avutil-60.dll`
- `swresample-6.dll`
- `swscale-9.dll`
- `avcodec-62.dll`

You can produce them with this repository's self-build script (see below), or use the FFmpeg 8.1 `lgpl-shared` build published by BtbN.

## Build from source

Requires Go 1.27.3 or later. The mygo command-line tool is declared with the `tool` directive in `go.mod` and is run through `go tool mygo`, so it needs no separate installation. `make lint` also needs [golangci-lint](https://golangci-lint.run/) installed.

```sh
git clone https://github.com/Rehtt/ard-view.git
cd ard-view

make test            # run all tests, without opening a window
make lint            # go vet and golangci-lint
make build-windows   # produce build/ard.exe (cgo disabled, GUI subsystem)
make package         # package with mygo build into build/package/windows-amd64/
```

You can cross-compile the Windows build on WSL or Linux without a Windows development environment. `make package` copies the files in `resources/windows-amd64/` next to the exe. Copy the contents of `build/ffmpeg-dist/` into that directory before packaging to get the same result as a Release.

### Build FFmpeg yourself (optional)

`make ffmpeg` cross-compiles a trimmed FFmpeg 8.1.4 with mingw-w64. It includes only H.264, HEVC, and AAC decoding and D3D11VA/DXVA2 hardware decoding, and is licensed under LGPL 2.1+.

```sh
sudo pacman -S --needed gcc mingw-w64-gcc nasm make diffutils   # Arch example
mkdir -p build/ffmpeg-dl
curl -fL -o build/ffmpeg-dl/ffmpeg-8.1.4.tar.xz https://ffmpeg.org/releases/ffmpeg-8.1.4.tar.xz
make ffmpeg
```

The script verifies the SHA-256 of the tarball and, after the build, puts the DLLs and license files in `build/ffmpeg-dist/`.

### Release

Pushing an annotated tag that starts with `v` triggers `.github/workflows/release.yml`. It builds the FFmpeg DLLs, runs the tests, packages the Windows build with `mygo build`, and creates a GitHub Release. The Release title is the first line of the tag message and the body is the rest. A version with `-` (such as `v0.2.0-beta.1`) is marked as a pre-release.

```sh
git tag -a v0.1.0 -F release-notes.md   # first line is the title, then a blank line, then the body
git push origin v0.1.0
```

A lightweight tag (`git tag v0.1.0`) has no message, and the workflow fails right away.

## Directory layout

```
cmd/ard/          application entry point
ui/               mygo views and windowless tests
internal/         protocol and session implementation (does not depend on mygo)
  remote/         set up the TCP connection and finish authentication
  rfb/            RFB version handshake and message read/write
  auth/           Apple authentication (SRP-6a and RSA1 wrapping for types 33 and 36)
  record/         AES-128-CBC record layer
  session/        session flow
  mvs/            Adaptive (0x3f3) tile decoding
  hpmedia/        high performance mode: offer/answer, SRTP, H.264 and HEVC depacketizing
  hpstream/       high performance mode: UDP send and receive
  frames/         hands frames over between the read goroutine and the UI thread
  audioout/       audio output
  input/          key mapping and coordinate conversion
  profiles/       device profile persistence
  winhook/        Windows low-level keyboard hook
  tcpinfo/        read TCP latency
decode/           decode H.264, HEVC and AAC through FFmpeg
tools/            standalone command-line tools
  ardprobe/       protocol probe: list auth types, sign in, save the first frame
  ffmpeg/         FFmpeg self-build script
  h264png/        decode a given frame of an H.264 or HEVC stream to PNG offline
  aacstat/        offline statistics of the decoding result of an audio dump
  genicon/        generate the application icon
resources/        resources packaged with the application
PROJECT.md        technology choices, architecture, and phase plan
```

`internal/` does not depend on mygo. `ui/` only handles display and input capture.

## Protocol references and licenses

The protocol details draw on the following community resources. Where they differ, the measured behavior of the target Mac wins:

- [zDesk](https://github.com/andrewtheguy/zdesk) (MIT): standard mode protocol documentation, and some of its code was ported. The ported code in `internal/mvs/` and `internal/hpmedia/` carries `LICENSE-zdesk`.
- [Pomona](https://github.com/dehesselle/pomona) (MIT): standard mode protocol documentation.
- [iShareScreen](https://github.com/renegadelink/isharescreen) (AGPL-3.0): used only as a protocol reference. None of its code was copied.

## License

This project is released under the [MIT License](LICENSE).

Third-party components:

- [mygo](https://github.com/egoist/mygo), [pion/rtp](https://github.com/pion/rtp), [pion/srtp](https://github.com/pion/srtp): MIT.
- `golang.org/x/sys`, `golang.org/x/term`: BSD-3-Clause.
- FFmpeg: LGPL 2.1+. The program only loads the DLLs dynamically at run time and does not link them statically. The GPL, version3, and nonfree options were turned off at build time. The Release archive includes `COPYING.LGPLv2.1` and `FFMPEG-BUILD.txt`; the latter records the source address, SHA-256, and configure arguments.
- mingw-w64 winpthreads: statically linked into the FFmpeg DLLs. The archive includes its license `COPYING.MinGW-w64-runtime.txt`.
