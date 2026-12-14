package input

// Preset 决定 PC 修饰键发成哪个 Mac 修饰键。
type Preset int

const (
	// PresetMac：Ctrl→Command，Alt→Option，Win→Control。习惯 Mac 快捷键位置（Ctrl+C 复制）。
	PresetMac Preset = iota
	// PresetPC：按 Mac 键盘位置：Ctrl→Control，Win→Option，Alt→Command；右 Ctrl→Option。会话默认值。
	PresetPC
)

// X11 修饰键 keysym。Mac 端 Meta 是 Option，Super 是 Command。
const (
	keysymControlL = 0xffe3
	keysymControlR = 0xffe4
	keysymMetaL    = 0xffe7
	keysymMetaR    = 0xffe8
	keysymSuperL   = 0xffeb
	keysymSuperR   = 0xffec
)

// Keysym 返回 USB HID usage（键盘页 0x07）对应的 X11 keysym，未知键返回 0, false。
// 字符键按不带 Shift 的美式布局给出。
// Mac 端的修饰键跟随 keysym：大写字母、符号的 keysym 自带 Shift，
// 按住 Shift 时若仍发小写 keysym，Shift 会被丢掉。需要带 Shift 的字符时用 KeysymShift。
func Keysym(usage uint16, p Preset) (uint32, bool) {
	u := uint32(usage)
	switch {
	case u >= 0x04 && u <= 0x1d: // A–Z
		return 0x61 + (u - 0x04), true
	case u >= 0x1e && u <= 0x26: // 1–9
		return 0x31 + (u - 0x1e), true
	case u >= 0x3a && u <= 0x45: // F1–F12
		return 0xffbe + (u - 0x3a), true
	case u >= 0x68 && u <= 0x73: // F13–F24
		return 0xffca + (u - 0x68), true
	case u >= 0x59 && u <= 0x61: // 小键盘 1–9
		return 0xffb1 + (u - 0x59), true
	}
	if ks, ok := fixedKeysyms[usage]; ok {
		return ks, true
	}
	ctrl, alt, win := [2]uint32{keysymSuperL, keysymSuperR}, [2]uint32{keysymMetaL, keysymMetaR}, [2]uint32{keysymControlL, keysymControlR}
	if p == PresetPC {
		// 按 Mac 键盘位置：Ctrl→Control，Win→Option，Alt→Command；右 Ctrl→Option。
		ctrl = [2]uint32{keysymControlL, keysymMetaR}
		alt = [2]uint32{keysymSuperL, keysymSuperR}
		win = [2]uint32{keysymMetaL, keysymMetaR}
	}
	switch usage {
	case 0xe0:
		return ctrl[0], true
	case 0xe4:
		return ctrl[1], true
	case 0xe2:
		return alt[0], true
	case 0xe6:
		return alt[1], true
	case 0xe3:
		return win[0], true
	case 0xe7:
		return win[1], true
	}
	return 0, false
}

// KeysymShift 与 Keysym 相同，但 shift 为真时字符键按美式布局给出 Shift 后的字符
// （A–Z、数字行符号、标点），其余键不变。
func KeysymShift(usage uint16, p Preset, shift bool) (uint32, bool) {
	ks, ok := Keysym(usage, p)
	if !ok || !shift {
		return ks, ok
	}
	switch {
	case usage >= 0x04 && usage <= 0x1d: // a–z → A–Z
		return ks - 0x20, true
	case usage >= 0x1e && usage <= 0x27: // 1–9、0
		return uint32("!@#$%^&*()"[usage-0x1e]), true
	}
	if s, ok := shiftedPunct[usage]; ok {
		return s, true
	}
	return ks, true
}

// shiftedPunct 是标点键按住 Shift 后的字符。
var shiftedPunct = map[uint16]uint32{
	0x2d: '_', 0x2e: '+', 0x2f: '{', 0x30: '}', 0x31: '|',
	0x33: ':', 0x34: '"', 0x35: '~', 0x36: '<', 0x37: '>', 0x38: '?',
	0x64: '>',
}

// IsModifier 报告 usage 是否修饰键（Ctrl、Shift、Alt、Win，左右），释放时修饰键排在后面。
func IsModifier(usage uint16) bool {
	return usage >= 0xe0 && usage <= 0xe7
}

var fixedKeysyms = map[uint16]uint32{
	0x27: 0x30, 0x28: 0xff0d, 0x29: 0xff1b, 0x2a: 0xff08, 0x2b: 0xff09, 0x2c: 0x20,
	0x2d: 0x2d, 0x2e: 0x3d, 0x2f: 0x5b, 0x30: 0x5d, 0x31: 0x5c,
	0x33: 0x3b, 0x34: 0x27, 0x35: 0x60, 0x36: 0x2c, 0x37: 0x2e, 0x38: 0x2f,
	0x39: 0xffe5,
	0x49: 0xff63, 0x4a: 0xff50, 0x4b: 0xff55, 0x4c: 0xffff, 0x4d: 0xff57, 0x4e: 0xff56,
	0x4f: 0xff53, 0x50: 0xff51, 0x51: 0xff54, 0x52: 0xff52,
	0x53: 0xff7f, 0x54: 0xffaf, 0x55: 0xffaa, 0x56: 0xffad, 0x57: 0xffab, 0x58: 0xff8d,
	0x62: 0xffb0, 0x63: 0xffae, 0x67: 0xffbd,
	0x64: 0x3c,
	0xe1: 0xffe1, 0xe5: 0xffe2,
}
