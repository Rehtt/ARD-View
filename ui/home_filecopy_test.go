package ui

import (
	"errors"
	"image"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Rehtt/ard-view/internal/profiles"
	"github.com/Rehtt/ard-view/internal/session"
	"github.com/Rehtt/ard-view/ui/locales"
	"github.com/egoist/mygo/ui"
)

func clickHomeTransferControl(t *testing.T, tt *appTester, name string) {
	t.Helper()
	if err := tt.Click(name); err != nil {
		t.Fatal(err)
	}
}

func homeTransferButton(t *testing.T, tt *appTester, index int) ui.Point {
	t.Helper()
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && info.Name == locales.TransferFiles() && !info.Offscreen {
			if index == 0 {
				return info.Bounds.Center()
			}
			index--
		}
	}
	t.Fatalf("找不到卡片传输按钮：%q", tt.Texts())
	return ui.Point{}
}

func checkHomeTransfer(t *testing.T, tt *appTester, title string) {
	t.Helper()
	checkTransferDialogOpen(t, tt)
	if !tt.HasExactText(title) || !tt.HasExactText(locales.SavedDevices()) || tt.HasExactText(locales.Disconnect()) {
		t.Fatalf("应在首页显示设备 %q 的传输弹窗：%q", title, tt.Texts())
	}
}

func TestHomeTransferPasswordAndCardActivation(t *testing.T) {
	p := profiles.Profile{ID: "dev1", Name: "书房", Host: "study.local", Port: 5999, User: "alice", Adaptive: true}
	st := newFakeStore(p)
	tt, dialed, reply := setupWith(t, st)
	defer tt.Close()
	if !tt.HasExactText(locales.TransferFiles()) {
		t.Fatalf("卡片应显示传输文件：%q", tt.Texts())
	}
	tt.ClickCount(homeTransferButton(t, tt, 0), 2)
	if !tt.HasExactText(locales.EnterPassword()) {
		t.Fatalf("应询问密码：%q", tt.Texts())
	}
	clickHomeTransferControl(t, tt, locales.Cancel())
	if len(dialed) != 0 {
		t.Fatal("取消密码后不应拨号")
	}
	for _, wantErr := range []error{errors.New("rejected"), nil} {
		clickHomeTransferControl(t, tt, locales.TransferFiles())
		typeInto(t, tt, locales.Password(), testPW)
		clickHomeTransferControl(t, tt, locales.SavePassword())
		clickHomeTransferControl(t, tt, locales.Connect())
		if got := waitDial(t, tt, dialed); got != (dialCall{p.Host, p.User, testPW, p.Port, false, false, true, false, false}) {
			t.Fatalf("传输拨号参数 = %+v", got)
		}
		if len(st.setCalls()) != 0 || st.saveCount() != 0 {
			t.Fatal("认证完成前不应保存")
		}
		if wantErr != nil {
			reply <- func() (Remote, error) { return nil, wantErr }
			until(t, tt, "连接失败", func() bool { return tt.HasExactText(locales.ConnectionFailed(p.Title() + " · " + wantErr.Error())) })
			if tt.HasExactText(locales.FileTransferTitle()) || !tt.HasExactText(p.Host) || !tt.HasExactText(locales.StatusError()) {
				t.Fatalf("失败后应留在首页：%q", tt.Texts())
			}
			continue
		}
		r := newFakeRemote()
		reply <- func() (Remote, error) { return r, nil }
		checkHomeTransfer(t, tt, p.Title())
		untilSaved(t, tt, st, "保存 LastUsed 与凭据设置", func(d profiles.Data) bool {
			return d.Profiles[0].SavePassword && !d.Profiles[0].LastUsed.IsZero()
		})
		until(t, tt, "保存密码", func() bool { return slices.Equal(st.setCalls(), []pwCall{{p.ID, testPW}}) })
		closeTransferDialog(t, tt)
		if r.closes.Load() != 1 {
			t.Fatal("空闲关闭应断开一次")
		}
	}
	_, got := connectCard(t, tt, dialed, reply, p.Title())
	if !got.adaptive || got.hp || got.noFramebufferRequests {
		t.Fatalf("双击卡片应使用设备的桌面选项：%+v", got)
	}
}

func TestHomeTransferPasswordLookupFailure(t *testing.T) {
	p := devProfile()
	p.HighPerformance = true
	st := newFakeStore(p)
	st.pwErr = errors.New("no credential")
	tt, dialed, reply := setupWith(t, st)
	defer tt.Close()
	clickHomeTransferControl(t, tt, locales.TransferFiles())
	until(t, tt, "读取密码失败后询问", func() bool { return tt.HasExactText(locales.EnterPassword()) })
	typeInto(t, tt, locales.Password(), "entered")
	clickHomeTransferControl(t, tt, locales.Connect())
	reply <- func() (Remote, error) { return newFakeRemote(), nil }
	if got := waitDial(t, tt, dialed); got != (dialCall{p.Host, p.User, "entered", p.EffectivePort(), false, false, true, false, false}) {
		t.Fatalf("传输拨号参数 = %+v", got)
	}
	checkHomeTransfer(t, tt, p.Title())
}

type homeTransferRemote struct{ *fakeRemote }

func (*homeTransferRemote) Framebuffer() *image.RGBA { panic("传输会话访问了画面") }

func TestHomeTransferUploadAndDeviceIsolation(t *testing.T) {
	first, second := devProfile(), devProfile()
	first.Name, first.HighPerformance = "书房", true
	second.ID, second.Host, second.Name, second.User = "dev2", "other.local", "客厅", "bob"
	st := newFakeStore(first, second)
	st.secrets[second.ID] = "second-password"
	st.data.Settings.ClipboardToMac = true
	st.data.Settings.ClipboardFromMac = true
	local := writeTestFile(t, t.TempDir(), "report.txt", "hello")
	stubOpenDialog(t, []string{local}, nil)
	tt, dialed, reply := setupWith(t, st)
	defer tt.Close()

	for i, p := range []profiles.Profile{first, second} {
		r := newFakeRemote()
		reply <- func() (Remote, error) { return &homeTransferRemote{r}, nil }
		tt.ClickAt(homeTransferButton(t, tt, i))
		if got := waitDial(t, tt, dialed); got != (dialCall{p.Host, p.User, st.secrets[p.ID], p.EffectivePort(), false, false, true, false, false}) {
			t.Fatalf("传输拨号参数 = %+v", got)
		}
		checkHomeTransfer(t, tt, p.Title())
		sendUpdate(tt, r, session.Update{MiscStatus: []uint16{2}, Resized: true, Layout: &session.Layout{Scale: 2}})
		clickHomeTransferControl(t, tt, locales.UploadFiles())
		dir := "/Users/" + p.User + "/Downloads"
		checkUploadMessages(t, waitFileCopyCalls(t, tt, r, 5), dir, "report.txt", []byte("hello"))
		until(t, tt, "等待 Mac 确认", func() bool { return tt.HasExactText(locales.UploadWaitingConfirm()) })
		checkTransferProgress(t, tt, 1, 0)
		if i == 0 {
			closeTransferDialog(t, tt)
			tt.ClickAt(homeTransferButton(t, tt, 1))
			if r.closes.Load() != 0 || len(dialed) != 0 || !tt.HasExactText(locales.HomeTransferBusy()) {
				t.Fatalf("隐藏期间另一设备不能替换会话：%q", tt.Texts())
			}
			tt.ClickAt(homeTransferButton(t, tt, 0))
			checkHomeTransfer(t, tt, p.Title())
			if !tt.HasExactText(locales.UploadWaitingConfirm()) || len(dialed) != 0 {
				t.Fatal("应继续显示同一会话的上传状态")
			}
			tt.Key(0, ui.KeyEscape)
			if tt.HasExactText(locales.FileTransferTitle()) || r.closes.Load() != 0 {
				t.Fatal("Esc 应只隐藏进行中的传输")
			}
		}
		sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{fileCopyStatusResponse(0, "report-2.txt")}})
		until(t, tt, "Mac 返回的实际保存地址", func() bool {
			return tt.HasExactText(locales.SaveLocation(dir + "/report-2.txt"))
		})
		if r.fetchCount() != 0 || len(r.sentContents()) != 0 || len(r.keyCalls()) != 0 || len(r.events()) != 0 ||
			len(r.scaleCalls()) != 0 || len(r.displaySent()) != 0 {
			t.Fatal("传输会话不应启用桌面功能")
		}
		tt.ClickAt(ui.Point{X: 2, Y: 2})
		until(t, tt, "点击遮罩关闭空闲连接", func() bool { return r.closes.Load() == 1 })
	}
}

func TestHomeTransferDownloadAndHiddenProgress(t *testing.T) {
	tmp := t.TempDir()
	dest := filepath.Join(tmp, "saved.txt")
	names := make(chan string, 2)
	answers := make(chan string, 2)
	answers <- ""
	answers <- dest
	old := saveFileDialog
	saveFileDialog = func(name string) (string, error) {
		names <- name
		return <-answers, nil
	}
	t.Cleanup(func() { saveFileDialog = old })
	tt, dialed, reply := setup(t)
	defer tt.Close()
	r := newFakeRemote()
	reply <- func() (Remote, error) { return r, nil }
	clickHomeTransferControl(t, tt, locales.TransferFiles())
	waitDial(t, tt, dialed)
	checkHomeTransfer(t, tt, devProfile().Title())
	clickHomeTransferControl(t, tt, locales.DownloadFile())
	clickHomeTransferControl(t, tt, locales.DownloadAction())
	if !tt.HasExactText(locales.ErrDownloadPathEmpty()) {
		t.Fatalf("应提示路径为空：%q", tt.Texts())
	}
	confirmDownloadDialog(t, tt, "relative.txt")
	if !tt.HasExactText(locales.ErrDownloadPathAbsolute()) || len(names) != 0 || len(r.fileCopyCalls()) != 0 {
		t.Fatalf("应拒绝相对路径：%q", tt.Texts())
	}
	clickHomeTransferControl(t, tt, locales.Cancel())
	checkHomeTransfer(t, tt, devProfile().Title())
	for range 2 {
		clickHomeTransferControl(t, tt, locales.DownloadFile())
		confirmDownloadDialog(t, tt, "/Users/alice/report.txt")
		until(t, tt, "保存对话框返回", func() bool {
			info, ok := tt.AccessByRole(ui.RoleButton, locales.DownloadFile())
			return len(names) == 1 && ok && !info.Disabled
		})
		if name := <-names; name != "report.txt" {
			t.Fatalf("默认保存名称 = %q", name)
		}
	}
	want, err := session.NewFileCopyStartFileSend("/Users/alice/report.txt")
	if err != nil {
		t.Fatal(err)
	}
	if got := waitFileCopyCalls(t, tt, r, 1); len(got) != 1 || !sameFileCopyMessage(got[0], want) {
		t.Fatalf("下载请求 = %+v", got)
	}
	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{
		fileCopyStatResponse(10), fileCopyAttrsResponse("report.txt", 10), fileCopyDataResponse("hello"),
	}})
	until(t, tt, "半程进度", func() bool { return tt.HasExactText("50%") })
	checkTransferProgress(t, tt, 0.5, 0)
	tt.ClickAt(ui.Point{X: 2, Y: 2})
	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{fileCopyDataResponse("wor")}})
	if tt.HasExactText(locales.FileTransferTitle()) || r.closes.Load() != 0 {
		t.Fatal("遮罩应只隐藏传输，进度更新应保持隐藏")
	}
	tt.ClickAt(homeTransferButton(t, tt, 0))
	until(t, tt, "重开后显示最新进度", func() bool { return tt.HasExactText("80%") })
	closeTransferDialog(t, tt)
	sendUpdate(tt, r, session.Update{FileCopy: []session.FileCopyMessage{fileCopyDataResponse("ld"), fileCopyEndResponse(0)}})
	until(t, tt, "完成后重新打开", func() bool { return tt.HasExactText(locales.DownloadSuccess(dest)) })
	if !tt.HasExactText(locales.SaveLocation(dest)) {
		t.Fatalf("应显示保存位置：%q", tt.Texts())
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != "helloworld" {
		t.Fatalf("下载内容 = %q, %v", data, err)
	}
	if entries := dirEntries(t, tmp); !slices.Equal(entries, []string{"saved.txt"}) {
		t.Fatalf("下载目录 = %q", entries)
	}
	tt.Key(0, ui.KeyEscape)
	until(t, tt, "Esc 关闭空闲连接", func() bool { return r.closes.Load() == 1 })
}

func TestHomeTransferConnectionLostAndUnsupported(t *testing.T) {
	tt, dialed, reply := setup(t)
	defer tt.Close()
	local := writeTestFile(t, t.TempDir(), "report.txt", "hello")
	stubOpenDialog(t, []string{local}, nil)
	first := newFakeRemote()
	reply <- func() (Remote, error) { return first, nil }
	clickHomeTransferControl(t, tt, locales.TransferFiles())
	waitDial(t, tt, dialed)
	checkHomeTransfer(t, tt, devProfile().Title())
	clickHomeTransferControl(t, tt, locales.UploadFiles())
	waitFileCopyCalls(t, tt, first, 5)
	first.errs <- errors.New("test read error")
	until(t, tt, "显示断开错误", func() bool { return tt.HasExactText(locales.ConnectionLost("test read error")) })
	if tt.HasExactText(locales.FileTransferTitle()) || first.closes.Load() != 1 {
		t.Fatal("断线应清理弹窗和连接")
	}
	second := newFakeRemote()
	second.noFileCopy = true
	reply <- func() (Remote, error) { return second, nil }
	clickHomeTransferControl(t, tt, locales.TransferFiles())
	waitDial(t, tt, dialed)
	until(t, tt, "显示不支持提示", func() bool { return tt.HasExactText(locales.FileCopyUnsupported()) })
	if tt.HasExactText(locales.FileTransferTitle()) || second.closes.Load() != 1 || len(second.fileCopyCalls()) != 0 {
		t.Fatal("不支持的连接应直接关闭")
	}
}
