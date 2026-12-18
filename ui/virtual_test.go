package ui

import (
	"image"
	"sync"
	"testing"
	"time"

	"github.com/Rehtt/ard-view/internal/profiles"
)

// vdRemote 是虚拟显示器会话的假 Remote：标准 RFB 画面，加记录尺寸的 ResizeDisplay。
type vdRemote struct {
	*fakeRemote
	rmu     sync.Mutex
	resizes []image.Point
}

func (r *vdRemote) ResizeDisplay(w, h int) error {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	r.resizes = append(r.resizes, image.Pt(w, h))
	return nil
}

func (r *vdRemote) resizeCalls() []image.Point {
	r.rmu.Lock()
	defer r.rmu.Unlock()
	return append([]image.Point(nil), r.resizes...)
}

func vdProfile() profiles.Profile {
	p := devProfile()
	p.Adaptive, p.VirtualDisplay = true, true
	return p
}

func connectVD(t *testing.T, p profiles.Profile) (*appTester, *vdRemote, dialCall, *fakeStore) {
	t.Helper()
	store := newFakeStore(p)
	tt, dialed, reply := setupWith(t, store)
	r := &vdRemote{fakeRemote: newFakeRemote()}
	reply <- func() (Remote, error) { return r, nil }
	doubleClick(t, tt, "mac.local")
	got := waitDial(t, tt, dialed)
	until(t, tt, "会话视图", func() bool { return tt.HasExactText("断开") })
	return tt, r, got, store
}

// 画质第四项：Adaptive 与虚拟显示器同时为真；高性能优先；没有 Adaptive 的旧数据按无损显示。
func TestEditQualityVirtualDisplay(t *testing.T) {
	for _, c := range []struct {
		q       int
		adp, hp bool
		vd      bool
	}{{0, false, false, false}, {1, true, false, false}, {2, false, true, false}, {3, true, false, true}} {
		f := newEditForm(vdProfile(), false)
		f.quality.Set(c.q)
		p, msg := f.validate()
		if msg != "" || p.Adaptive != c.adp || p.HighPerformance != c.hp || p.VirtualDisplay != c.vd {
			t.Fatalf("quality=%d：%+v %q", c.q, p, msg)
		}
	}
	if q := newEditForm(vdProfile(), false).quality.Peek(); q != 3 {
		t.Fatalf("虚拟显示器应为第四项，实际 %d", q)
	}
	hpvd := vdProfile()
	hpvd.HighPerformance = true
	if q := newEditForm(hpvd, false).quality.Peek(); q != 2 {
		t.Fatalf("高性能优先，实际 %d", q)
	}
	noAdaptive := vdProfile()
	noAdaptive.Adaptive = false
	if q := newEditForm(noAdaptive, false).quality.Peek(); q != 0 {
		t.Fatalf("没有 Adaptive 的虚拟显示器标记应按无损显示，实际 %d", q)
	}
}

func TestEditQualityVirtualDisplaySaved(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, _, _ := setupWith(t, st)
	defer tt.Close()
	menuPick(t, tt, "mac.local", "配置…")
	if err := tt.Click("虚拟显示器"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatal(err)
	}
	d := untilSaved(t, tt, st, "保存画质", func(d profiles.Data) bool { return len(d.Profiles) == 1 && d.Profiles[0].VirtualDisplay })
	if p := d.Profiles[0]; !p.Adaptive || p.HighPerformance {
		t.Fatalf("保存结果 %+v", p)
	}
}

// 拨号参数：虚拟显示器与 Adaptive 同时为真；高性能时不带虚拟显示器。
func TestDialVirtualDisplayOptions(t *testing.T) {
	tt, _, got, _ := connectVD(t, vdProfile())
	tt.Close()
	if !got.virtual || !got.adaptive || got.hp {
		t.Fatalf("拨号参数 %+v", got)
	}
	both := vdProfile()
	both.HighPerformance = true
	tt, _, got, _ = connectHPWith(t, &fakeDecoder{w: 64, h: 48}, nil, both)
	tt.Close()
	if got.virtual || got.adaptive || !got.hp {
		t.Fatalf("高性能优先时的拨号参数 %+v", got)
	}
	// 旧数据：只有虚拟显示器标记、没有 Adaptive，不启用。
	old := vdProfile()
	old.Adaptive = false
	tt, _, got, _ = connectVD(t, old)
	tt.Close()
	if got.virtual {
		t.Fatalf("没有 Adaptive 时不应启用虚拟显示器：%+v", got)
	}
}

// 虚拟显示器会话：有分辨率菜单，没有缩放和显示器菜单；缩放选项即使是"适应窗口"也不发 SetServerScaling。
func TestVirtualDisplaySessionMenus(t *testing.T) {
	old := windowDPIScale
	windowDPIScale = func(uintptr) float64 { return 1 }
	defer func() { windowDPIScale = old }()
	p := vdProfile()
	p.Scale = scaleFit
	tt, r, _, _ := connectVD(t, p)
	defer tt.Close()
	if _, ok := tt.Find("分辨率"); !ok {
		t.Fatal("虚拟显示器会话应有分辨率菜单")
	}
	if _, ok := tt.Find("缩放"); ok {
		t.Fatal("虚拟显示器会话不应有缩放菜单")
	}
	if _, ok := tt.Find("显示器"); ok {
		t.Fatal("虚拟显示器会话不应有显示器菜单")
	}
	withFrame(t, tt, r.fakeRemote, 3000, 2400)
	tt.Resize(900, 600)
	tt.Advance(2 * time.Second)
	time.Sleep(50 * time.Millisecond)
	if n := len(r.scaleCalls()); n != 0 {
		t.Fatalf("虚拟显示器会话不应发 SetServerScaling：%v", r.scaleCalls())
	}
}

// 跟随窗口：防抖后请求元素尺寸；固定分辨率：立即请求并保存，窗口变化不再请求。
func TestVirtualDisplayResolution(t *testing.T) {
	old := windowDPIScale
	windowDPIScale = func(uintptr) float64 { return 1 }
	defer func() { windowDPIScale = old }()
	tt, r, _, store := connectVD(t, vdProfile())
	defer tt.Close()
	tt.Resize(900, 600)
	tt.Advance(time.Second)
	until(t, tt, "跟随窗口请求", func() bool { return len(r.resizeCalls()) >= 1 })
	box, ok := tt.Find("远程画面")
	if !ok {
		t.Fatal("找不到画面元素")
	}
	if got, want := r.resizeCalls()[0], hpTarget(float64(box.W), float64(box.H), 1); got != want {
		t.Fatalf("请求 %v，期望 %v", got, want)
	}
	base := len(r.resizeCalls())
	chooseHPRes(t, tt, "1280×720")
	until(t, tt, "固定分辨率请求", func() bool { return len(r.resizeCalls()) == base+1 })
	if got := r.resizeCalls()[base]; got != image.Pt(1280, 720) {
		t.Fatalf("请求 %v", got)
	}
	until(t, tt, "已保存", func() bool {
		d, ok := store.last()
		return ok && len(d.Profiles) == 1 && d.Profiles[0].HPResolution == hpResIdx(t, "1280×720")
	})
	tt.Resize(1100, 800)
	tt.Advance(2 * time.Second)
	time.Sleep(50 * time.Millisecond)
	if n := len(r.resizeCalls()); n != base+1 {
		t.Fatalf("固定分辨率不应随窗口请求：%v", r.resizeCalls())
	}
}

// 设备配置对话框：无损和 Adaptive 显示缩放，高性能和虚拟显示器显示分辨率，两者互斥。
func TestEditDialogScaleOrResolution(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, _, _ := setupWith(t, st)
	defer tt.Close()
	menuPick(t, tt, "mac.local", "配置…")
	has := func(label string) bool {
		_, ok := tt.Find(label)
		return ok
	}
	for _, c := range []struct {
		click string
		res   bool
	}{{"虚拟显示器", true}, {"无损", false}, {"高性能", true}, {"Adaptive", false}} {
		if err := tt.Click(c.click); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if has("分辨率") != c.res || has("缩放") == c.res {
			t.Fatalf("点 %s：分辨率=%v 缩放=%v", c.click, has("分辨率"), has("缩放"))
		}
	}
}

// 在对话框里选分辨率后保存，HPResolution 写入所选项的下标；缩放保持原值。
func TestEditDialogResolutionSaved(t *testing.T) {
	p := devProfile()
	p.Scale = 2
	st := newFakeStore(p)
	tt, _, _ := setupWith(t, st)
	defer tt.Close()
	menuPick(t, tt, "mac.local", "配置…")
	if err := tt.Click("高性能"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("分辨率"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("1920×1080"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatal(err)
	}
	want := hpResIdx(t, "1920×1080")
	d := untilSaved(t, tt, st, "保存分辨率", func(d profiles.Data) bool { return len(d.Profiles) == 1 && d.Profiles[0].HPResolution == want })
	if p := d.Profiles[0]; !p.HighPerformance || p.Scale != 2 {
		t.Fatalf("保存结果 %+v", p)
	}
}

// 表单层：已保存的分辨率下标回显，越界归零。
func TestEditFormHPResolution(t *testing.T) {
	p := devProfile()
	p.HPResolution = 3
	if got := newEditForm(p, false).hpRes.Peek(); got != 3 {
		t.Fatalf("回显 %d", got)
	}
	p.HPResolution = 99
	if got := newEditForm(p, false).hpRes.Peek(); got != 0 {
		t.Fatalf("越界应归零，实际 %d", got)
	}
}
