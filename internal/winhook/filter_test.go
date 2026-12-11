package winhook

import "testing"

func TestFilterWin(t *testing.T) {
	var f Filter
	for _, c := range []struct {
		vk    uint32
		usage uint16
	}{{0x5B, 0xE3}, {0x5C, 0xE7}} {
		u, ok := f.Handle(Event{VK: c.vk, Down: true})
		if !ok || u != c.usage {
			t.Fatalf("vk %#x 按下：%#x %v", c.vk, u, ok)
		}
		u, ok = f.Handle(Event{VK: c.vk})
		if !ok || u != c.usage {
			t.Fatalf("vk %#x 抬起：%#x %v", c.vk, u, ok)
		}
		if f.Pending(c.vk) {
			t.Fatal("抬起后表应清空")
		}
	}
}

func TestFilterWinUpWithoutDown(t *testing.T) {
	var f Filter
	if u, ok := f.Handle(Event{VK: 0x5B}); ok || u != 0 {
		t.Fatalf("没有按下记录的 Win 抬起不应拦截：%#x %v", u, ok)
	}
}

func TestFilterAltTab(t *testing.T) {
	var f Filter
	if _, ok := f.Handle(Event{VK: 0x09, Down: true}); ok {
		t.Fatal("没有 Alt 的 Tab 不应拦截")
	}
	if _, ok := f.Handle(Event{VK: 0x09}); ok {
		t.Fatal("没有 Alt 的 Tab 抬起不应拦截")
	}
	u, ok := f.Handle(Event{VK: 0x09, Down: true, Alt: true})
	if !ok || u != 0x2B {
		t.Fatalf("Alt+Tab：%#x %v", u, ok)
	}
	// 先松开 Alt，再松开 Tab，仍然拦截，之后表清空。
	u, ok = f.Handle(Event{VK: 0x09})
	if !ok || u != 0x2B {
		t.Fatalf("Tab 抬起：%#x %v", u, ok)
	}
	if f.Pending(0x09) {
		t.Fatal("表应清空")
	}
	if _, ok := f.Handle(Event{VK: 0x09}); ok {
		t.Fatal("第二次抬起不应拦截")
	}
}

func TestFilterEsc(t *testing.T) {
	var f Filter
	if _, ok := f.Handle(Event{VK: 0x1B, Down: true}); ok {
		t.Fatal("单独 Esc 不应拦截")
	}
	if _, ok := f.Handle(Event{VK: 0x1B, Down: true, Shift: true}); ok {
		t.Fatal("Shift+Esc 不应拦截")
	}
	for _, ev := range []Event{{VK: 0x1B, Down: true, Alt: true}, {VK: 0x1B, Down: true, Ctl: true}} {
		u, ok := f.Handle(ev)
		if !ok || u != 0x29 {
			t.Fatalf("%+v：%#x %v", ev, u, ok)
		}
		if _, ok := f.Handle(Event{VK: 0x1B}); !ok {
			t.Fatal("抬起应拦截")
		}
	}
}

func TestFilterInjected(t *testing.T) {
	var f Filter
	if _, ok := f.Handle(Event{VK: 0x5B, Down: true, Injected: true}); ok {
		t.Fatal("注入事件不应拦截")
	}
	f.Handle(Event{VK: 0x5B, Down: true})
	if _, ok := f.Handle(Event{VK: 0x5B, Injected: true}); ok {
		t.Fatal("注入的抬起不应拦截")
	}
	if !f.Pending(0x5B) {
		t.Fatal("注入事件不应改变表")
	}
}

func TestFilterOtherKeys(t *testing.T) {
	var f Filter
	for _, vk := range []uint32{0x41, 0x52, 0x2E} {
		if u, ok := f.Handle(Event{VK: vk, Down: true, Alt: true, Ctl: true}); ok || u != 0 {
			t.Fatalf("vk %#x 不应拦截", vk)
		}
	}
}

func TestFilterAltSpace(t *testing.T) {
	var f Filter
	for _, ev := range []Event{{VK: 0x20, Down: true}, {VK: 0x20, Down: true, Ctl: true}} {
		if u, ok := f.Handle(ev); ok || u != 0 {
			t.Fatalf("%+v 不应拦截", ev)
		}
	}
	if _, ok := f.Handle(Event{VK: 0x20, Down: true, Alt: true, Injected: true}); ok {
		t.Fatal("注入的 Alt+Space 不应拦截")
	}
	u, ok := f.Handle(Event{VK: 0x20, Down: true, Alt: true})
	if !ok || u != 0x2C {
		t.Fatalf("Alt+Space：%#x %v", u, ok)
	}
	// 先松 Alt 再松 Space，Space 抬起仍被拦，之后表清空。
	u, ok = f.Handle(Event{VK: 0x20})
	if !ok || u != 0x2C {
		t.Fatalf("Space 抬起：%#x %v", u, ok)
	}
	if f.Pending(0x20) {
		t.Fatal("表应清空")
	}
}
