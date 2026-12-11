//go:build !windows

package audioout

import "errors"

// Open 在非 Windows 平台上不可用。
func Open() (Player, error) { return nil, errors.New("audioout: 仅支持 Windows") }
