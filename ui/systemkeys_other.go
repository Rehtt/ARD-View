//go:build !windows

package ui

func ourWindowForegroundOS(uintptr) bool { return false }
