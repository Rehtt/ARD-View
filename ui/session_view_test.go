package ui

import (
	"errors"
	"github.com/egoist/mygo/ui"
	"slices"
	"testing"
	"time"
)

func clickViewControl(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	if err := tt.Click(name); err != nil {
		t.Fatal(err)
	}
}

func enterViewMode(t *testing.T, tt *ui.Tester, mode string) {
	t.Helper()
	clickViewControl(t, tt, "视图")
	if !menuChecked(t, tt)["普通窗口"] {
		t.Fatal("新会话应为普通窗口")
	}
	if err := tt.ChooseMenuItem(mode); err != nil {
		t.Fatal(err)
	}
	tt.Advance(200 * time.Millisecond)
	if tt.HasExactText("视图") {
		t.Fatal("进入全屏后应收起顶栏")
	}
}

func revealViewBar(t *testing.T, tt *ui.Tester) {
	t.Helper()
	tt.MoveTo(ui.Point{X: 200, Y: 3})
	tt.Advance(200 * time.Millisecond)
	if !tt.HasExactText("视图") {
		t.Fatal("上沿 4 DIP 内应显示顶栏")
	}
}

func TestSessionViewModes(t *testing.T) {
	for _, hp := range []bool{false, true} {
		name := "标准"
		if hp {
			name = "高性能"
		}
		t.Run(name, func(t *testing.T) {
			var native []bool
			prev := setNativeFullscreen
			setNativeFullscreen = func(on bool) { native = append(native, on) }
			defer func() { setNativeFullscreen = prev }()
			var tt *ui.Tester
			if hp {
				tt, _, _ = connectHP(t, &fakeDecoder{w: 64, h: 48})
			} else {
				tt, _ = connectOK(t)
			}
			defer tt.Close()
			normal, _ := tt.Find("远程画面")
			enterViewMode(t, tt, "窗口全屏")
			full, _ := tt.Find("远程画面")
			if full != (ui.Rect{W: 960, H: 640}) || len(native) > 0 {
				t.Fatalf("窗口全屏区域 %+v，原生调用 %v", full, native)
			}
			revealViewBar(t, tt)
			if r, _ := tt.Find("远程画面"); r != full {
				t.Fatalf("顶栏改变了画面尺寸 %+v", r)
			}
			clickViewControl(t, tt, "视图")
			clickViewControl(t, tt, "全屏")
			tt.Advance(200 * time.Millisecond)
			revealViewBar(t, tt)
			clickViewControl(t, tt, "视图")
			clickViewControl(t, tt, "窗口全屏")
			tt.Advance(200 * time.Millisecond)
			revealViewBar(t, tt)
			clickViewControl(t, tt, "视图")
			clickViewControl(t, tt, "普通窗口")
			tt.Advance(time.Second)
			if r, _ := tt.Find("远程画面"); r != normal || !slices.Equal(native, []bool{true, false}) || !tt.HasExactText("视图") {
				t.Fatalf("普通窗口未恢复：画面 %+v，原生调用 %v", r, native)
			}
		})
	}
}

func TestSessionViewHoverAndInput(t *testing.T) {
	tt, r := connectOK(t)
	defer tt.Close()
	withFrame(t, tt, r, 960, 640)
	enterViewMode(t, tt, "窗口全屏")
	tt.MoveTo(ui.Point{X: 480, Y: 4})
	if tt.HasExactText("视图") {
		t.Fatal("4 DIP 外误触发顶栏")
	}
	center := ui.Point{X: 480, Y: 320}
	edge := ui.Point{X: 480, Y: 2}
	tt.PressButton(center, 0, 1)
	tt.MoveTo(edge)
	tt.Advance(time.Second)
	if tt.HasExactText("视图") {
		t.Fatal("远程拖拽经过上沿时弹出了顶栏")
	}
	tt.ReleaseButton(edge, 0)
	until(t, tt, "远程拖动和抬起", func() bool { return slices.Contains(r.events(), sentEvent{x: 480, y: 2}) })
	if !slices.Contains(r.events(), sentEvent{mask: 1, x: 480, y: 2}) {
		t.Fatalf("远程拖拽丢失：%+v", r.events())
	}
	revealViewBar(t, tt)
	button, _ := tt.Find("状态")
	tt.MoveTo(button.Center())
	tt.Advance(time.Second)
	if !tt.HasExactText("视图") {
		t.Fatal("指针在按钮上时顶栏被收起")
	}
	clickViewControl(t, tt, "状态")
	row, ok := tt.Find("延迟")
	if !ok {
		t.Fatal("状态菜单未打开")
	}
	tt.MoveTo(row.Center())
	tt.Advance(time.Second)
	if !tt.HasExactText("视图") {
		t.Fatal("菜单展开时顶栏被收起")
	}
	tt.Key(0, ui.KeyEscape)
	tt.MoveTo(center)
	tt.Advance(400 * time.Millisecond)
	if !tt.HasExactText("视图") {
		t.Fatal("顶栏提前收起")
	}
	tt.Advance(300 * time.Millisecond)
	if tt.HasExactText("视图") {
		t.Fatal("离开顶栏后未收起")
	}
	tt.MoveTo(ui.Point{X: 470, Y: 310})
	until(t, tt, "远程坐标", func() bool { return slices.Contains(r.events(), sentEvent{x: 470, y: 310}) })
	for _, ev := range r.events() {
		if ev.mask != 0 && (ev.x != 480 || (ev.y != 2 && ev.y != 320)) {
			t.Fatalf("本地点击传到远端：%+v", ev)
		}
	}
}

func TestSessionViewDisconnect(t *testing.T) {
	for _, lost := range []bool{false, true} {
		name := "主动断开"
		if lost {
			name = "连接中断"
		}
		t.Run(name, func(t *testing.T) {
			var calls []bool
			prev := setNativeFullscreen
			setNativeFullscreen = func(on bool) { calls = append(calls, on) }
			defer func() { setNativeFullscreen = prev }()
			tt, dial, reply := setup(t)
			defer tt.Close()
			r, _ := connectCard(t, tt, dial, reply, "mac.local")
			enterViewMode(t, tt, "全屏")
			revealViewBar(t, tt)
			if lost {
				clickViewControl(t, tt, "视图")
				r.errs <- errors.New("eof")
			} else {
				clickViewControl(t, tt, "断开")
			}
			until(t, tt, "设备页", func() bool { return tt.HasExactText("保存的设备") })
			if !slices.Equal(calls, []bool{true, false}) {
				t.Fatalf("原生全屏未还原：%v", calls)
			}
			connectCard(t, tt, dial, reply, "mac.local")
			tt.Advance(time.Second)
			clickViewControl(t, tt, "视图")
			if !menuChecked(t, tt)["普通窗口"] {
				t.Fatal("重连后未恢复普通窗口")
			}
		})
	}
}
