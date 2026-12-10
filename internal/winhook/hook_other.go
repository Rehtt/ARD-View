//go:build !windows

package winhook

import "errors"

var errUnsupported = errors.New("winhook: 仅支持 Windows")

// Install 在非 Windows 平台上不可用。
func Install(onKey func(Event) (usage uint16, swallow bool)) (uninstall func(), err error) {
	return nil, errUnsupported
}
