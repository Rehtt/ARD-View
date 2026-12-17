package ui

import (
	"errors"
	"slices"
	"testing"

	"github.com/Rehtt/ard-view/internal/session"
	"github.com/Rehtt/ard-view/ui/locales"
	"github.com/egoist/mygo"
)

func chooseTrayItem(item *mygo.MenuItem) { item.Click(item, nil) }

func hideHome(t *testing.T, tt *appTester) {
	t.Helper()
	tt.requestClose()
	tt.Frame()
	if err := tt.home.Click(locales.MinimizeToTray()); err != nil {
		t.Fatal(err)
	}
	if !tt.hidden || tt.closed || tt.tray.destroyed {
		t.Fatal("隐藏主窗口应保留托盘和应用")
	}
}

func TestTrayMenuFollowsProfiles(t *testing.T) {
	tt, _, _ := setupWith(t, newFakeStore())
	defer tt.Close()
	check := func(want ...string) {
		t.Helper()
		quick := tt.tray.menu.Items()[1]
		var got []string
		for _, item := range quick.Submenu {
			got = append(got, item.Label)
		}
		if !slices.Equal(got, want) || quick.Disabled != (len(want) == 0) {
			t.Fatalf("菜单 %v，禁用 %t，期望 %v", got, quick.Disabled, want)
		}
	}
	check()
	addDevice(t, tt, "", "desk.local", "alice", "", false)
	check("desk.local")
	addDevice(t, tt, "Studio", "other.local", "bob", "", false)
	menuPick(t, tt, "desk.local", "配置…")
	typeInto(t, tt, "名称", "Desk")
	if err := tt.Click("保存"); err != nil {
		t.Fatal(err)
	}
	menuPick(t, tt, "Desk", "复制")
	check("Desk", "Studio", "Desk 副本")
	menuPick(t, tt, "Desk", "删除…")
	if err := tt.Click("删除"); err != nil {
		t.Fatal(err)
	}
	typeInto(t, tt, locales.Search(), "Studio")
	check("Studio", "Desk 副本")
	for _, tag := range []string{"en", "zh-Hant", "zh-Hans"} {
		tt.home.SetLocale(tag)
		items, msg := tt.tray.menu.Items(), locales.In(tag)
		if len(items) != 3 || items[0].Label != msg.ShowMainWindow() || items[1].Label != msg.QuickConnect() || items[2].Label != msg.QuitApp() {
			t.Fatalf("%s 托盘菜单翻译或顺序错误", tag)
		}
	}
}

func TestTrayQuickConnectAndQuit(t *testing.T) {
	first, second := devProfile(), devProfile()
	first.Name, second.Name = "Desk", "Desk"
	second.ID, second.Host = "other", "other.local"
	tt, dialed, reply := setupWith(t, newFakeStore(first, second))
	defer tt.Close()
	hideHome(t, tt)
	quick := tt.tray.menu.Items()[1].Submenu[1]
	chooseTrayItem(quick)
	chooseTrayItem(quick)
	if got := waitDial(t, tt, dialed); got.host != second.Host || got.password != testPW {
		t.Fatalf("拨号参数 %v", got)
	}
	if len(tt.windows) != 1 || !tt.windows[0].view.HasExactText(locales.ConnectingToDevice()) || !tt.hidden {
		t.Fatal("托盘拨号期间应只显示加载窗口")
	}
	loading := tt.windows[0]
	r := newFakeRemote()
	reply <- func() (Remote, error) { return r, nil }
	until(t, tt, "会话窗口", func() bool { return loading.view.HasExactText(locales.Disconnect()) })
	w := tt.windows[0]
	if len(tt.windows) != 1 || w != loading || !tt.hidden || tt.Tester != w.view {
		t.Fatal("成功连接应只显示会话窗口")
	}
	tt.minimized = true
	chooseTrayItem(tt.tray.menu.Items()[0])
	if tt.hidden || tt.minimized || tt.Tester != tt.home {
		t.Fatal("应恢复并聚焦原主窗口")
	}
	hideHome(t, tt)
	w.minimized = true
	chooseTrayItem(quick)
	tt.Frame()
	if len(dialed) != 0 || w.minimized || tt.Tester != w.view || r.closes.Load() != 0 {
		t.Fatal("重复连接应激活原会话")
	}
	chooseTrayItem(tt.tray.menu.Items()[2])
	tt.Frame()
	if tt.hidden || tt.Tester != tt.home || !tt.HasText(locales.ConfirmQuitSessions(1)) || tt.HasText(locales.MinimizeToTray()) {
		t.Fatal("托盘退出应恢复主界面并确认断开")
	}
	if err := tt.Click(locales.Cancel()); err != nil {
		t.Fatal(err)
	}
	if r.closes.Load() != 0 || tt.closed {
		t.Fatal("取消退出应保留会话")
	}
	chooseTrayItem(tt.tray.menu.Items()[2])
	tt.Frame()
	if err := tt.Click(locales.DisconnectAndQuit()); err != nil {
		t.Fatal(err)
	}
	if !tt.closed || !tt.tray.destroyed || r.closes.Load() != 1 {
		t.Fatal("确认后应清理会话和托盘")
	}
}

func TestTrayPasswordAndDialFailure(t *testing.T) {
	p := devProfile()
	st := newFakeStore(p)
	delete(st.secrets, p.ID)
	tt, dialed, reply := setupWith(t, st)
	defer tt.Close()
	hideHome(t, tt)
	quick := tt.tray.menu.Items()[1].Submenu[0]
	chooseTrayItem(quick)
	until(t, tt, "托盘连接缺少密码", func() bool { return tt.Focused(locales.Password()) })
	prompt := tt.windows[0]
	if !tt.hidden || tt.home.HasExactText(locales.EnterPassword()) || !prompt.view.HasExactText(p.Title()) {
		t.Fatal("应保留隐藏的主窗口，并在密码窗口显示设备名")
	}
	prompt.minimized = true
	chooseTrayItem(quick)
	tt.Frame()
	if !tt.hidden || len(dialed) != 0 || len(tt.windows) != 1 || tt.windows[0] != prompt || prompt.minimized {
		t.Fatal("应恢复已有密码提示")
	}
	typeInto(t, tt, locales.Password(), testPW)
	if err := tt.Click(locales.Connect()); err != nil {
		t.Fatal(err)
	}
	waitDial(t, tt, dialed)
	w := tt.windows[0]
	if w == prompt || len(tt.windows) != 1 || !w.view.HasExactText(locales.ConnectingToDevice()) {
		t.Fatal("提交密码应关闭弹窗并进入加载窗口")
	}
	reply <- func() (Remote, error) { return nil, errors.New("offline") }
	until(t, tt, "原窗口显示拨号错误", func() bool { return w.view.HasText(locales.ConnectionFailed(p.Title() + " · offline")) })
	if !tt.hidden || tt.home.HasText("offline") || len(st.setCalls()) != 0 || tt.home.HasText(locales.InSession()) {
		t.Fatal("失败应留在远程窗口，且不保存密码")
	}
	if err := tt.Click(locales.Close()); err != nil {
		t.Fatal(err)
	}
	if len(tt.windows) != 0 || !tt.hidden {
		t.Fatal("关闭错误窗口应保留隐藏的主窗口")
	}
}

func TestTrayIdleQuitAndCreationFailure(t *testing.T) {
	tt, _, _ := setup(t)
	hideHome(t, tt)
	chooseTrayItem(tt.tray.menu.Items()[2])
	tt.Frame()
	if !tt.closed || !tt.tray.destroyed {
		t.Fatal("空闲时应直接退出并移除图标")
	}
	tt = &appTester{}
	tt.mountHome(nil, newFakeStore(), func() (systemTray, error) { return nil, errors.New("tray unavailable") })
	if tt.hidden {
		t.Fatal("创建失败应保留可见主窗口")
	}
	tt.requestClose()
	if !tt.closed {
		t.Fatal("创建失败时空闲主窗口应可直接关闭")
	}
}

func TestTrayKeepsHomeUploadRunning(t *testing.T) {
	path := writeTestFile(t, t.TempDir(), "notes.txt", "hello")
	stubOpenDialog(t, []string{path}, nil)
	tt, dialed, reply := setup(t)
	defer tt.Close()
	r := newFakeRemote()
	reply <- func() (Remote, error) { return r, nil }
	clickHomeTransferControl(t, tt, locales.TransferFiles())
	waitDial(t, tt, dialed)
	checkHomeTransfer(t, tt, devProfile().Title())
	clickHomeTransferControl(t, tt, locales.UploadFiles())
	waitFileCopyCalls(t, tt, r, 5)
	hideHome(t, tt)
	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{fileCopyStatusResponse(0, "notes.txt")}})
	until(t, tt, "后台上传完成", func() bool { return tt.home.HasText(locales.SaveLocation("/Users/alice/Downloads/notes.txt")) })
	if !tt.hidden || r.closes.Load() != 0 {
		t.Fatal("文件传输应在隐藏的主窗口中继续")
	}
	chooseTrayItem(tt.tray.menu.Items()[2])
	tt.Frame()
	if tt.hidden || !tt.home.HasText(locales.QuitStopsTransfer()) {
		t.Fatal("托盘退出应说明传输连接的影响")
	}
	clickHomeTransferControl(t, tt, locales.DisconnectAndQuit())
	if !tt.closed || !tt.tray.destroyed || r.closes.Load() != 1 {
		t.Fatal("应释放文件传输连接和托盘")
	}
}

func TestTrayPasswordCancel(t *testing.T) {
	for _, tc := range []struct {
		name                string
		hidden, readFailure bool
	}{
		{"没有保存密码", true, false}, {"凭据读取失败", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := devProfile()
			p.SavePassword = tc.readFailure
			st := newFakeStore(p)
			if tc.readFailure {
				st.pwErr = errors.New("locked")
			}
			tt, dialed, _ := setupWith(t, st)
			defer tt.Close()
			if tc.hidden {
				hideHome(t, tt)
			}
			quick := tt.tray.menu.Items()[1].Submenu[0]
			for _, closeButton := range []bool{false, true} {
				chooseTrayItem(quick)
				until(t, tt, "密码框获得焦点", func() bool { return tt.Focused(locales.Password()) })
				if tt.hidden != tc.hidden || len(tt.windows) != 1 || !tt.Tester.HasExactText(p.Title()) {
					t.Fatal("密码窗口或主窗口可见状态错误")
				}
				if closeButton {
					tt.windows[0].Close()
				} else if err := tt.Click(locales.Cancel()); err != nil {
					t.Fatal(err)
				}
				settle(tt)
				if len(tt.windows) != 0 || tt.hidden != tc.hidden || len(dialed) != 0 || len(st.setCalls()) != 0 {
					t.Fatal("取消密码输入后应释放窗口和设备，且不拨号或保存")
				}
			}
		})
	}
}
