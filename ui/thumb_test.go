package ui

import (
	"context"
	"errors"
	"image"
	"image/color"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Rehtt/ard-view/decode"
	"github.com/Rehtt/ard-view/internal/profiles"
	"github.com/Rehtt/ard-view/internal/session"
	"github.com/Rehtt/ard-view/ui/locales"
	"github.com/egoist/mygo/ui"
)

func TestThumbRGBA(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 1600, 1200))
	for y := range 1200 {
		for x := range 1600 {
			c := color.RGBA{R: 200, G: 10, B: 30, A: 255}
			if x >= 800 {
				c = color.RGBA{R: 10, G: 20, B: 220, A: 255}
			}
			src.SetRGBA(x, y, c)
		}
	}
	got := thumbRGBA(src)
	// 4:3 的画面要盖住 400×240，按宽度缩到 400×300。
	if got.Rect.Dx() != 400 || got.Rect.Dy() != 300 {
		t.Fatalf("截图尺寸 %v，期望 400×300", got.Rect.Size())
	}
	if l, r := got.RGBAAt(10, 150), got.RGBAAt(390, 150); l != (color.RGBA{200, 10, 30, 255}) || r != (color.RGBA{10, 20, 220, 255}) {
		t.Fatalf("左右颜色 %v %v", l, r)
	}
	small := image.NewRGBA(image.Rect(0, 0, 8, 6))
	if got := thumbRGBA(small); got.Rect != small.Rect {
		t.Fatalf("小画面不应放大：%v", got.Rect)
	}
	if thumbRGBA(nil) != nil || thumbYUV(nil) != nil {
		t.Fatal("没有帧时应返回 nil")
	}
}

func TestThumbYUV(t *testing.T) {
	const w, h = 16, 8
	near := func(c color.RGBA, r, g, b int) bool {
		d := func(a uint8, b int) bool { return int(a)-b <= 3 && b-int(a) <= 3 }
		return d(c.R, r) && d(c.G, g) && d(c.B, b)
	}
	// BT.709 有限范围：白 (235,128,128)，纯红 (63,102,240)。
	for _, tc := range []struct {
		name    string
		y, u, v byte
		r, g, b int
	}{{"白", 235, 128, 128, 255, 255, 255}, {"红", 63, 102, 240, 255, 0, 0}, {"黑", 16, 128, 128, 0, 0, 0}} {
		nv12 := &decode.YUVFrame{Width: w, Height: h, Format: decode.NV12, Matrix: decode.BT709, Strides: [3]int{w, w}}
		i420 := &decode.YUVFrame{Width: w, Height: h, Format: decode.I420, Matrix: decode.BT709, Strides: [3]int{w, w / 2, w / 2}}
		nv12.Planes[0], i420.Planes[0] = make([]byte, w*h), make([]byte, w*h)
		nv12.Planes[1] = make([]byte, w*h/2)
		i420.Planes[1], i420.Planes[2] = make([]byte, w*h/4), make([]byte, w*h/4)
		for i := range w * h {
			nv12.Planes[0][i], i420.Planes[0][i] = tc.y, tc.y
		}
		for i := range w * h / 4 {
			nv12.Planes[1][2*i], nv12.Planes[1][2*i+1] = tc.u, tc.v
			i420.Planes[1][i], i420.Planes[2][i] = tc.u, tc.v
		}
		for _, f := range []*decode.YUVFrame{nv12, i420} {
			got := thumbYUV(f)
			if got.Rect.Dx() != w || got.Rect.Dy() != h || !near(got.RGBAAt(w-1, h-1), tc.r, tc.g, tc.b) {
				t.Fatalf("%s（格式 %d）：尺寸 %v，颜色 %v", tc.name, f.Format, got.Rect.Size(), got.RGBAAt(w-1, h-1))
			}
		}
	}
}

// cardImages 数出首页上的图像元素：只有带截图的卡片有，断开后截图保留。
func cardImages(tt *appTester) int {
	n := 0
	for _, info := range tt.home.AccessAll() {
		if info.Role == ui.RoleImage {
			n++
		}
	}
	return n
}

func TestHomeCardStatusAndShot(t *testing.T) {
	tt, dialed, reply := setup(t)
	defer tt.Close()
	if !tt.HasExactText(locales.StatusIdle()) || cardImages(tt) != 0 {
		t.Fatalf("未连接的卡片应显示 %q 且没有截图：%q", locales.StatusIdle(), tt.Texts())
	}
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	withFrame(t, tt, r, 80, 60)
	backToHome(tt)
	if !tt.home.HasExactText(locales.InSession()) || cardImages(tt) != 1 {
		t.Fatalf("会话中的卡片应显示 %q 和截图（%d 张）：%q", locales.InSession(), cardImages(tt), tt.home.Texts())
	}
	r.errs <- errors.New("掉线")
	until(t, tt, "断开后显示错误", func() bool { return tt.home.HasExactText(locales.StatusError()) })
	if cardImages(tt) != 1 {
		t.Fatal("断开后卡片应保留最后一张截图")
	}
	// 再次连接后错误状态清除。
	connectCard(t, tt, dialed, reply, "mac.local")
	backToHome(tt)
	if tt.home.HasExactText(locales.StatusError()) || !tt.home.HasExactText(locales.InSession()) {
		t.Fatalf("重新连接后应显示 %q：%q", locales.InSession(), tt.home.Texts())
	}
}

func TestFileStoreShots(t *testing.T) {
	f := &fileStore{path: filepath.Join(t.TempDir(), "profiles.json")}
	if b, err := f.LoadShot("dev1"); err == nil || len(b) != 0 {
		t.Fatalf("没有截图时应读不到：%d 字节，err %v", len(b), err)
	}
	for _, data := range []string{"first", "second"} {
		if err := f.SaveShot("dev1", []byte(data)); err != nil {
			t.Fatal(err)
		}
		if b, err := f.LoadShot("dev1"); err != nil || string(b) != data {
			t.Fatalf("读回 %q，err %v", b, err)
		}
	}
	if err := f.DeleteShot("dev1"); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteShot("dev1"); err != nil {
		t.Fatalf("删除不存在的截图不应出错：%v", err)
	}
	if _, err := f.LoadShot("dev1"); err == nil {
		t.Fatal("删除后不应再读到")
	}
	for _, id := range []string{"", "../profiles", `a\b`, "a/b", "a.jpg"} {
		if f.SaveShot(id, []byte("x")) == nil || f.DeleteShot(id) == nil {
			t.Fatalf("设备 ID %q 应被拒绝", id)
		}
		if _, err := f.LoadShot(id); err == nil {
			t.Fatalf("设备 ID %q 应被拒绝", id)
		}
	}
}

// shotFakeStore 在 fakeStore 之上把截图存在内存里。
type shotFakeStore struct {
	*fakeStore
	shotMu sync.Mutex
	shots  map[string][]byte
}

func (s *shotFakeStore) LoadShot(id string) ([]byte, error) {
	s.shotMu.Lock()
	defer s.shotMu.Unlock()
	return s.shots[id], nil
}

func (s *shotFakeStore) SaveShot(id string, jpeg []byte) error {
	s.shotMu.Lock()
	defer s.shotMu.Unlock()
	s.shots[id] = jpeg
	return nil
}

func (s *shotFakeStore) DeleteShot(id string) error {
	s.shotMu.Lock()
	defer s.shotMu.Unlock()
	delete(s.shots, id)
	return nil
}

func (s *shotFakeStore) has(id string) bool {
	s.shotMu.Lock()
	defer s.shotMu.Unlock()
	return decodeShot(s.shots[id]) != nil
}

func TestShotPersistsAndCoverSwitch(t *testing.T) {
	st := &shotFakeStore{fakeStore: newFakeStore(devProfile()), shots: map[string][]byte{}}
	dialed := make(chan dialCall, 4)
	reply := make(chan func() (Remote, error), 4)
	dial := func(_ context.Context, host string, port int, user, password string, opts session.Options) (Remote, error) {
		dialed <- dialCall{host: host}
		return (<-reply)()
	}

	// 会话里的截图写到存储；关闭会话窗口后仍在。
	tt := newAppTester(dial, st)
	r, _ := connectCard(t, tt, dialed, reply, "mac.local")
	withFrame(t, tt, r, 80, 60)
	tt.windows[0].Close()
	backToHome(tt)
	until(t, tt, "截图落盘", func() bool { return st.has("dev1") })
	tt.Close()

	// 重新启动后从存储读回，卡片直接显示截图。
	tt = newAppTester(dial, st)
	defer tt.Close()
	until(t, tt, "启动时读回截图", func() bool { return cardImages(tt) == 1 })

	// 关掉封面开关：卡片不再显示截图，存储里的也删掉。
	menuPick(t, tt, "mac.local", "配置…")
	if err := tt.Click(locales.UseShotCover()); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("保存"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "关闭封面后清掉截图", func() bool { return cardImages(tt) == 0 && !st.has("dev1") })
	if d := untilSaved(t, tt, st.fakeStore, "保存开关", func(d profiles.Data) bool { return len(d.Profiles) == 1 && d.Profiles[0].NoShotCover }); !d.Profiles[0].NoShotCover {
		t.Fatal("开关应保存到设备配置")
	}

	// 开关关着时，新的会话不产生截图。
	r, _ = connectCard(t, tt, dialed, reply, "mac.local")
	withFrame(t, tt, r, 80, 60)
	tt.windows[0].Close()
	backToHome(tt)
	settle(tt)
	if cardImages(tt) != 0 || st.has("dev1") {
		t.Fatal("关闭封面后不应再保存或显示截图")
	}
}
