package ui

import (
	"testing"

	"github.com/Rehtt/ard-view/internal/hpstream"
	"github.com/Rehtt/ard-view/internal/profiles"
)

// 编码选择只在高性能时出现；虚拟显示器、无损、Adaptive 都不显示。
func TestEditDialogCodecOnlyHighPerformance(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, _, _ := setupWith(t, st)
	defer tt.Close()
	menuPick(t, tt, "mac.local", "配置…")
	for _, c := range []struct {
		click string
		codec bool
	}{{"高性能", true}, {"虚拟显示器", false}, {"无损", false}, {"Adaptive", false}, {"高性能", true}} {
		if err := tt.Click(c.click); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		_, ok := tt.Find("编码")
		if ok != c.codec {
			t.Fatalf("点 %s：编码选择 %v", c.click, ok)
		}
	}
}

// 在对话框里选 HEVC 后保存，HEVC 写入设备；再改回 H.264 保存，HEVC 清掉。
func TestEditDialogCodecSaved(t *testing.T) {
	st := newFakeStore(devProfile())
	tt, _, _ := setupWith(t, st)
	defer tt.Close()
	menuPick(t, tt, "mac.local", "配置…")
	for _, c := range []string{"高性能", "HEVC", "保存"} {
		if err := tt.Click(c); err != nil {
			t.Fatal(err)
		}
	}
	d := untilSaved(t, tt, st, "保存 HEVC", func(d profiles.Data) bool { return len(d.Profiles) == 1 && d.Profiles[0].HEVC })
	if p := d.Profiles[0]; !p.HighPerformance {
		t.Fatalf("保存结果 %+v", p)
	}
	menuPick(t, tt, "mac.local", "配置…")
	for _, c := range []string{"H.264", "保存"} {
		if err := tt.Click(c); err != nil {
			t.Fatal(err)
		}
	}
	untilSaved(t, tt, st, "保存 H.264", func(d profiles.Data) bool { return len(d.Profiles) == 1 && !d.Profiles[0].HEVC })
}

// 表单层：HEVC 回显；非高性能画质保存时保留原值。
func TestEditFormHEVC(t *testing.T) {
	p := hpProfile()
	p.HEVC = true
	f := newEditForm(p, false)
	if f.codec.Peek() != 1 {
		t.Fatalf("回显 %d", f.codec.Peek())
	}
	got, msg := f.validate()
	if msg != "" || !got.HEVC {
		t.Fatalf("%+v %q", got, msg)
	}
	f.quality.Set(1)
	if got, _ := f.validate(); !got.HEVC || got.HighPerformance {
		t.Fatalf("非高性能应保留 HEVC：%+v", got)
	}
	if f := newEditForm(hpProfile(), false); f.codec.Peek() != 0 {
		t.Fatalf("默认应为 H.264：%d", f.codec.Peek())
	}
}

// 拨号参数：HEVC 只在高性能下为真，且解码器工厂收到同样的参数。
func TestDialHEVCOptions(t *testing.T) {
	for _, c := range []struct {
		name    string
		hp, vd  bool
		hevc    bool
		want    bool
		decoder bool // 是否创建解码器
	}{
		{"高性能+HEVC", true, false, true, true, true},
		{"高性能+H.264", true, false, false, false, true},
		{"非高性能带 HEVC 标记", false, true, true, false, false},
	} {
		p := devProfile()
		p.Adaptive, p.VirtualDisplay, p.HighPerformance, p.HEVC = c.vd, c.vd, c.hp, c.hevc
		var asked []bool
		old := newVideoDecoder
		newVideoDecoder = func(hevc bool) (videoDecoder, error) {
			asked = append(asked, hevc)
			return &fakeDecoder{w: 64, h: 48}, nil
		}
		store := newFakeStore(p)
		tt, dialed, reply := setupWith(t, store)
		if c.hp {
			reply <- func() (Remote, error) { return newHPRemote(), nil }
		} else {
			reply <- func() (Remote, error) { return newFakeRemote(), nil }
		}
		doubleClick(t, tt, "mac.local")
		got := waitDial(t, tt, dialed)
		until(t, tt, "会话视图", func() bool { return tt.HasExactText("断开") })
		tt.Close()
		newVideoDecoder = old
		if got.hevc != c.want {
			t.Errorf("%s：拨号 HEVC=%v", c.name, got.hevc)
		}
		if c.decoder && (len(asked) != 1 || asked[0] != c.want) {
			t.Errorf("%s：解码器参数 %v", c.name, asked)
		}
		if !c.decoder && len(asked) != 0 {
			t.Errorf("%s：不应创建解码器 %v", c.name, asked)
		}
	}
}

// 诊断行在 HP： 后显示编码。
func TestHPDiagnosticCodec(t *testing.T) {
	tt, _, _ := connectHPStats(t, &fakeDecoder{w: 64, h: 48}, &hpstream.Stats{Stage: "已应答", Codec: "HEVC"})
	defer tt.Close()
	toggleDebug(t, tt)
	until(t, tt, "诊断行", func() bool { return tt.HasText("HP：HEVC · 已应答 · ") })
}
