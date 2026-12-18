package profiles

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLoadMissing(t *testing.T) {
	d, err := Load(filepath.Join(t.TempDir(), "none.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Profiles) != 0 {
		t.Fatalf("profiles = %v", d.Profiles)
	}
	if d.Settings != DefaultSettings() {
		t.Fatalf("settings = %+v", d.Settings)
	}
}

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "dir", "p.json")
	in := Data{
		Profiles: []Profile{
			{ID: "a", Name: "Mac", Host: "mac.local", Port: 9002, User: "u", SavePassword: true, Adaptive: true, Scale: 3, HPResolution: 4,
				LastUsed: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
			{ID: "b", Host: "10.0.0.1"},
		},
		Settings: Settings{ShowFPS: false, ShowLatency: true, ShowSpeed: false, ShowDuration: false, ShowMemory: true, SystemKeys: true, ShowDebug: true, ReverseScroll: true},
	}
	if err := Save(path, in); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(content, []byte(`"reverseScroll"`)) {
		t.Fatal("JSON 应包含 reverseScroll 字段")
	}
	out, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if out.Version != 1 || len(out.Profiles) != 2 || out.Settings != in.Settings {
		t.Fatalf("out = %+v", out)
	}
	for i := range in.Profiles {
		want, got := in.Profiles[i], out.Profiles[i]
		if !want.LastUsed.Equal(got.LastUsed) {
			t.Fatalf("LastUsed %v != %v", got.LastUsed, want.LastUsed)
		}
		got.LastUsed, want.LastUsed = time.Time{}, time.Time{}
		if got != want {
			t.Fatalf("profile %d: %+v != %+v", i, got, want)
		}
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("perm = %v", st.Mode().Perm())
		}
	}
}

func TestSaveNoTempLeft(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "p.json")
	for range 2 {
		if err := Save(path, Data{}); err != nil {
			t.Fatal(err)
		}
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 1 || ents[0].Name() != "p.json" {
		t.Fatalf("entries = %v", ents)
	}
}

func TestLoadBad(t *testing.T) {
	cases := map[string][]byte{
		"corrupt": []byte("{not json"),
		"version": []byte(`{"version": 2, "profiles": []}`),
		"missing": []byte(`{"profiles": []}`),
		"big":     bytes.Repeat([]byte(" "), 4<<20+1),
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "p.json")
			if err := os.WriteFile(path, content, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatal("want error")
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, content) {
				t.Fatal("file changed")
			}
		})
	}
}

func TestNormalize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.json")
	js := `{"version":1,"profiles":[
	 {"id":"1","host":"a","port":70000,"scale":9},
	 {"id":"2","host":""},
	 {"id":"","host":"c"},
	 {"id":"1","host":"dup"},
	 {"id":"3","host":"d","port":-1,"scale":-1,"hpResolution":-2},
	 {"id":"4","host":"e","port":65535,"scale":3,"hpResolution":5}]}`
	if err := os.WriteFile(path, []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []Profile{
		{ID: "1", Host: "a"},
		{ID: "3", Host: "d"},
		{ID: "4", Host: "e", Port: 65535, Scale: 3, HPResolution: 5},
	}
	if len(d.Profiles) != len(want) {
		t.Fatalf("profiles = %+v", d.Profiles)
	}
	for i := range want {
		if d.Profiles[i] != want[i] {
			t.Fatalf("%d: %+v != %+v", i, d.Profiles[i], want[i])
		}
	}
	if d.Settings != DefaultSettings() {
		t.Fatalf("settings = %+v", d.Settings)
	}
}

func TestJSONKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.json")
	js := `{"version":1,"profiles":[{"id":"x","name":"N","host":"h","port":5901,"user":"u",
	"savePassword":true,"adaptive":true,"scale":2,"lastUsed":"2026-03-04T05:06:07Z"}],
	"settings":{"showFps":false,"showLatency":false,"showSpeed":true,"systemKeys":true}}`
	if err := os.WriteFile(path, []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if d.Settings.ShowDebug {
		t.Fatal("ShowDebug 缺省应为 false")
	}
	p := d.Profiles[0]
	if p.ID != "x" || p.Name != "N" || p.Host != "h" || p.Port != 5901 || p.User != "u" ||
		!p.SavePassword || !p.Adaptive || p.Scale != 2 ||
		!p.LastUsed.Equal(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)) {
		t.Fatalf("profile = %+v", p)
	}
	if d.Settings != (Settings{ShowFPS: false, ShowLatency: false, ShowSpeed: true, ShowDuration: true, ShowMemory: true, SystemKeys: true, ClipboardToMac: true, ClipboardFromMac: true}) {
		t.Fatalf("settings = %+v", d.Settings)
	}
}

func TestAddressTitle(t *testing.T) {
	cases := []struct {
		p    Profile
		addr string
	}{
		{Profile{Host: "mac.local"}, "mac.local"},
		{Profile{Host: "mac.local", Port: 5900}, "mac.local"},
		{Profile{Host: "mac.local", Port: 9002}, "mac.local:9002"},
		{Profile{Host: "fe80::1", Port: 9002}, "[fe80::1]:9002"},
		{Profile{Host: "fe80::1"}, "[fe80::1]"},
	}
	for _, c := range cases {
		if got := c.p.Address(); got != c.addr {
			t.Errorf("Address(%+v) = %q, want %q", c.p, got, c.addr)
		}
		if got := c.p.Title(); got != c.addr {
			t.Errorf("Title(%+v) = %q, want %q", c.p, got, c.addr)
		}
	}
	if got := (Profile{Name: "书房", Host: "h"}).Title(); got != "书房" {
		t.Errorf("Title = %q", got)
	}
	if (Profile{}).EffectivePort() != 5900 || (Profile{Port: 7}).EffectivePort() != 7 {
		t.Error("EffectivePort")
	}
}

func TestNewID(t *testing.T) {
	a, b := NewID(), NewID()
	if a == b || len(a) != 32 || strings.Trim(a, "0123456789abcdef") != "" {
		t.Fatalf("ids = %q %q", a, b)
	}
}

func TestNoPasswordField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.json")
	d := Data{Profiles: []Profile{{ID: "a", Host: "h", User: "u", SavePassword: true}}}
	if err := Save(path, d); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// savePassword 是布尔开关，不是密码本身，故检查 "password" 的键时排除它。
	s := strings.ReplaceAll(strings.ToLower(string(raw)), "savepassword", "")
	if strings.Contains(s, "password") {
		t.Fatalf("出现 password 字段:\n%s", raw)
	}
}

func TestOldSettingsGetDurationMemoryDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.json")
	js := `{"version":1,"profiles":[],"settings":{"showFps":false,"showLatency":true,"showSpeed":false,"systemKeys":true}}`
	if err := os.WriteFile(path, []byte(js), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := Settings{ShowLatency: true, ShowDuration: true, ShowMemory: true, SystemKeys: true, ClipboardToMac: true, ClipboardFromMac: true}
	if d.Settings != want {
		t.Fatalf("settings = %+v，期望 %+v", d.Settings, want)
	}
	if err := Save(path, d); err != nil {
		t.Fatal(err)
	}
	d2, err := Load(path)
	if err != nil || d2.Settings != want {
		t.Fatalf("往返后 %+v, %v", d2.Settings, err)
	}
}

func TestNewSettingsFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.json")
	// 旧配置缺新字段：剪贴板两项默认 true，CtrlAsCommand 为 false，关闭时每次询问。
	if err := os.WriteFile(path, []byte(`{"version":1,"profiles":[],"settings":{"showFps":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !d.Settings.ClipboardToMac || !d.Settings.ClipboardFromMac || d.Settings.CtrlAsCommand || d.Settings.CloseAction != CloseActionAsk {
		t.Fatalf("旧配置默认值错误：%+v", d.Settings)
	}
	// 新字段往返。
	d.Settings.ClipboardToMac = false
	d.Settings.ClipboardFromMac = false
	d.Settings.CtrlAsCommand = true
	d.Settings.CloseAction = CloseActionTray
	if err := Save(path, d); err != nil {
		t.Fatal(err)
	}
	d2, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if d2.Settings.ClipboardToMac || d2.Settings.ClipboardFromMac || !d2.Settings.CtrlAsCommand || d2.Settings.CloseAction != CloseActionTray {
		t.Fatalf("往返后 %+v", d2.Settings)
	}
}

func TestVirtualDisplayField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.json")
	in := Data{Profiles: []Profile{
		{ID: "a", Host: "h", Adaptive: true, VirtualDisplay: true, HPResolution: 2},
		{ID: "b", Host: "h2"},
	}, Settings: DefaultSettings()}
	if err := Save(path, in); err != nil {
		t.Fatal(err)
	}
	out, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !out.Profiles[0].VirtualDisplay || out.Profiles[0].HPResolution != 2 || out.Profiles[1].VirtualDisplay {
		t.Fatalf("读回 %+v", out.Profiles)
	}
	// 旧文件没有该字段时为 false，其余字段不变。
	legacy := `{"version":1,"profiles":[{"id":"a","host":"h","adaptive":true,"scale":1}]}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if p := out.Profiles[0]; p.VirtualDisplay || !p.Adaptive || p.Scale != 1 {
		t.Fatalf("旧文件读回 %+v", p)
	}
}
