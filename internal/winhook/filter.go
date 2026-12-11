// Package winhook 拦截 Windows 吃掉的系统组合键（Win、Alt+Tab、Alt+Esc、Ctrl+Esc、Alt+Space），好转发给远程 Mac。
// 本包的逻辑部分不依赖平台，Windows 上的钩子安装见 hook_windows.go。
package winhook

// Event 是低级键盘钩子收到的一次按键。
type Event struct {
	VK       uint32 // Windows 虚拟键码
	Down     bool
	Alt      bool // 事件发生时 Alt 是否按住
	Ctl      bool // 事件发生时 Ctrl 是否按住
	Shift    bool
	Ext      bool // 扩展键标志（右 Ctrl、右 Alt、Win 等）
	Injected bool // 不是真实键盘产生的事件（SendInput 等）
}

const (
	vkTab   = 0x09
	vkEsc   = 0x1B
	vkSpace = 0x20
	vkLWin  = 0x5B
	vkRWin  = 0x5C
)

// usages 是会拦截的虚拟键码对应的 HID usage（键盘页 0x07）。
var usages = map[uint32]uint16{
	vkLWin:  0xE3,
	vkRWin:  0xE7,
	vkTab:   0x2B,
	vkEsc:   0x29,
	vkSpace: 0x2C,
}

// Filter 判断一次按键是否由我们拦截，只在一个线程上使用。
type Filter struct {
	swallow map[uint32]bool // 已被我们拦下按下的 VK，抬起也要拦
}

// Pending 报告 vk 的按下是否被拦过、抬起还没处理。
func (f *Filter) Pending(vk uint32) bool { return f.swallow[vk] }

// Handle 返回 HID usage 和是否拦截。不拦截时返回 0, false。
func (f *Filter) Handle(ev Event) (usage uint16, swallow bool) {
	if ev.Injected {
		return 0, false
	}
	usage, ok := usages[ev.VK]
	if !ok {
		return 0, false
	}
	if !ev.Down {
		// 按下被拦过的键，抬起也拦，即使修饰键已经先松开。
		if f.swallow[ev.VK] {
			delete(f.swallow, ev.VK)
			return usage, true
		}
		return 0, false
	}
	var want bool
	switch ev.VK {
	case vkLWin, vkRWin:
		want = true
	case vkTab:
		want = ev.Alt
	case vkEsc:
		want = ev.Alt || ev.Ctl
	case vkSpace:
		// Alt+Space 会被系统菜单或 PowerToys Run 等先拿走；Mac 键位下是 Cmd+Space。
		want = ev.Alt
	}
	if !want {
		return 0, false
	}
	if f.swallow == nil {
		f.swallow = map[uint32]bool{}
	}
	f.swallow[ev.VK] = true
	return usage, true
}
