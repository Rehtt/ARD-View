# ARD Viewer

ARD Viewer 是面向 Windows 的 Apple 屏幕共享（RFB 003.889）客户端，使用 Go 和 mygo 原生 UI。技术选型、架构和阶段计划见 `PROJECT.md`。

## 目录约定

- `cmd/ard/`：应用入口，负责创建窗口并装载视图。
- `ui/`：mygo 视图及其无窗口测试。
- `internal/`：协议与会话实现。协议层（`internal/`）不得依赖 mygo。
- `tools/`：独立的命令行工具。

## 验证命令

- `make test`：运行全部测试，默认不打开窗口。
- `make lint`：运行 `go vet` 和 `golangci-lint`。
- `make build-windows`：禁用 cgo，生成 `build/ard.exe`。
