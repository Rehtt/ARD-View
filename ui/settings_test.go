package ui

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Rehtt/ard-view/ui/locales"
)

func stubSettings(t *testing.T, chosen, version string) *[]string {
	t.Helper()
	oldSet, oldChosen, oldVer := setLocale, chosenLocale, appVersion
	var calls []string
	setLocale = func(tag string) { calls = append(calls, tag) }
	chosenLocale = func() string { return chosen }
	appVersion = func() string { return version }
	t.Cleanup(func() { setLocale, chosenLocale, appVersion = oldSet, oldChosen, oldVer })
	return &calls
}

func TestSettingsDialogShowsVersionAndLanguages(t *testing.T) {
	stubSettings(t, "", "1.2.3")
	tt, _, _ := setup(t)
	if err := tt.Click("设置"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"版本 1.2.3", "跟随系统", "English", "简体中文", "繁體中文", "关闭", repoURL} {
		if !tt.HasText(want) {
			t.Errorf("设置对话框缺少 %q，实际：%q", want, tt.Texts())
		}
	}
	if err := tt.Click("关闭"); err != nil {
		t.Fatal(err)
	}
	if tt.HasText("跟随系统") {
		t.Fatalf("关闭后对话框应消失，实际：%q", tt.Texts())
	}
}

func TestSettingsDevVersion(t *testing.T) {
	stubSettings(t, "", "")
	tt, _, _ := setup(t)
	if err := tt.Click("设置"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("开发版") {
		t.Fatalf("无版本号时应显示开发版，实际：%q", tt.Texts())
	}
}

func TestSettingsChooseLanguage(t *testing.T) {
	calls := stubSettings(t, "", "1.0.0")
	tt, _, _ := setup(t)
	if err := tt.Click("设置"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("繁體中文"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(*calls) != 1 || (*calls)[0] != "zh-Hant" {
		t.Fatalf("SetLocale 调用 = %q，期望 [zh-Hant]", *calls)
	}
	if err := tt.Click("跟随系统"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(*calls) != 2 || (*calls)[1] != "" {
		t.Fatalf("SetLocale 调用 = %q，期望第二次为空串", *calls)
	}
}

func catalogKeys(t *testing.T, tag string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile("locales/" + tag + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for k := range m {
		if !strings.HasPrefix(k, "@") {
			keys[k] = true
		}
	}
	return keys
}

func TestCatalogKeysMatch(t *testing.T) {
	en := catalogKeys(t, "en")
	for _, tag := range []string{"zh-Hans", "zh-Hant"} {
		got := catalogKeys(t, tag)
		for k := range en {
			if !got[k] {
				t.Errorf("%s.json 缺少 key %q", tag, k)
			}
		}
		for k := range got {
			if !en[k] {
				t.Errorf("%s.json 多出 key %q", tag, k)
			}
		}
	}
}

func TestEnglishMessages(t *testing.T) {
	en := locales.In("en")
	for got, want := range map[string]string{
		en.AddDevice():                    "Add device",
		en.DeleteDeviceConfirm("mac"):     "Delete mac?",
		en.DisplayItem(1, 1920, 1080):     "Display 1 (1920×1080)",
		en.SettingsVersion("1.0.0"):       "Version 1.0.0",
		en.StatFps(60):                    "60 fps",
		locales.In("zh-Hant").Settings():  "設定",
		locales.In("zh-Hans").NoDevices(): "还没有保存的设备，点 + 添加",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
