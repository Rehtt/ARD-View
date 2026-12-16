//go:build !windows

package ui

// windowDPIScaleOS 在非 Windows 平台上恒为 1。
func windowDPIScaleOS(uintptr) float64 { return 1 }
