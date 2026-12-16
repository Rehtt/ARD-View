package ui

import (
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Rehtt/ard-view/internal/session"
	"github.com/Rehtt/ard-view/ui/locales"
	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// fileTransferTimeout 是等待 Mac 文件传输响应的时限；测试中可临时改短。
var fileTransferTimeout = 30 * time.Second

// 原生文件对话框包装为包级变量，测试中可替换，避免无窗口环境触发 mygo 初始化。
var (
	openFilesDialog = func() ([]string, error) {
		return mygo.Dialog.Open(mygo.OpenDialogOptions{Title: locales.UploadFiles(), Multiple: true})
	}
	saveFileDialog = func(defaultName string) (string, error) {
		return mygo.Dialog.Save(mygo.SaveDialogOptions{Title: locales.DownloadDialogTitle(), DefaultPath: defaultName})
	}
)

const maxFileCopyPathLen = 65535

// fileCopySender 是 Remote 可选提供的 0x22 发送接口。
type fileCopySender interface {
	SendFileCopy(session.FileCopyMessage) error
}

// fileTransferSupported 返回 Mac 用于 0x22 发送的接口；ServerInit 不接受或未实现时为假。
func fileTransferSupported(r Remote) (fileCopySender, bool) {
	if r == nil || !r.ServerInit().Accepts(0x22) {
		return nil, false
	}
	sender, ok := r.(fileCopySender)
	return sender, ok
}

// fileUploadTargetDir 由登录用户计算上传到 Mac 的默认目录，使用 POSIX 路径。
func fileUploadTargetDir(user string) string {
	return path.Join("/Users", user, "Downloads")
}

// checkDownloadRemotePath 校验 Mac 文件路径并返回本地默认文件名；错误文字已本地化。
func checkDownloadRemotePath(remotePath string) (string, string) {
	switch {
	case remotePath == "":
		return "", locales.ErrDownloadPathEmpty()
	case !utf8.ValidString(remotePath) || strings.ContainsRune(remotePath, 0) || hasControlChar(remotePath):
		return "", locales.ErrDownloadPathInvalid()
	case len(remotePath) > maxFileCopyPathLen:
		return "", locales.ErrDownloadPathTooLong()
	case !strings.HasPrefix(remotePath, "/"):
		return "", locales.ErrDownloadPathAbsolute()
	case strings.HasSuffix(remotePath, "/"):
		return "", locales.ErrDownloadPathTrailingSlash()
	}
	base := path.Base(remotePath)
	if !session.ValidFileCopyName(base) {
		return "", locales.ErrDownloadPathInvalid()
	}
	return base, ""
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// fileTransferJob 是队列里的一次上传或下载任务。
type fileTransferJob struct {
	upload     bool
	localPath  string // 上传的本地文件或下载的本地保存路径
	name       string // 上传文件名或下载的默认文件名
	remotePath string // 下载的 Mac 路径
}

// fileTransferView 是文件传输弹窗显示的结构化状态。
type fileTransferView struct {
	Name        string // 文件名
	Destination string // 完整保存地址
	Message     string // 本地化状态/错误/成功文案
	Percent     int    // 0..100
	Started     bool   // 实际传输是否已开始（控制进度条显示）
	Running     bool   // 是否还在进行
}

// fileTransfers 是桌面和首页共用的传输控制状态，只在主线程访问。
type fileTransfers struct {
	remote           Remote
	files            *fileTransferManager
	fileTransfer     *ui.Signal[fileTransferView]
	fileTransferOpen *ui.Signal[bool]
	downloadOpen     *ui.Signal[bool]
	downloadPath     *ui.Signal[string]
	downloadErr      *ui.Signal[string]
	choosing         *ui.Signal[bool]
	home             bool
	closed           bool
	pending          int // 已入队且主线程还未收到终态的任务数
}

func newFileTransfers(c *ui.Context, remote Remote, sender fileCopySender, uploadDir string, home bool) *fileTransfers {
	a := &fileTransfers{
		remote:       remote,
		fileTransfer: ui.NewSignal(fileTransferView{}), fileTransferOpen: ui.NewSignal(home),
		downloadOpen: ui.NewSignal(false), downloadPath: ui.NewSignal(""), downloadErr: ui.NewSignal(""),
		choosing: ui.NewSignal(false), home: home,
	}
	a.files = newFileTransferManager(sender, uploadDir, func(view fileTransferView) {
		c.Post(func() {
			if a.closed {
				return
			}
			if !view.Running {
				a.pending--
			}
			a.applyFileTransferView(view)
		})
	})
	return a
}

func (a *fileTransfers) close() {
	a.closed = true
	a.files.close()
	a.fileTransferOpen.Set(false)
	a.downloadOpen.Set(false)
}

func (a *fileTransfers) enqueue(job fileTransferJob) {
	a.pending++
	a.files.enqueue(job)
}

// 首页弹窗已经在认证后打开，传输中的更新只刷新状态。桌面弹窗也会在任务开始时打开。
func (a *fileTransfers) applyFileTransferView(view fileTransferView) {
	if a.closed {
		return
	}
	prev := a.fileTransfer.Peek()
	a.fileTransfer.Set(view)
	if !view.Running || (!a.home && !prev.Running) {
		a.fileTransferOpen.Set(true)
	}
}

// fileTransferManager 串行处理一个会话内的文件传输任务，并接收读 goroutine 投递的 0x22 响应。
type fileTransferManager struct {
	sender    fileCopySender
	uploadDir string
	emit      func(fileTransferView) // 通过 c.Post 回到主线程写状态

	done      chan struct{}
	closeOnce sync.Once

	queueMu sync.Mutex
	queue   []fileTransferJob
	wake    chan struct{} // 容量 1

	inboxMu   sync.Mutex
	inbox     []session.FileCopyMessage
	inboxWake chan struct{} // 容量 1

	// 以下字段只在 worker goroutine 访问。
	disabled bool
}

var (
	errFileTransferClosed  = errors.New("文件传输已关闭")
	errFileTransferTimeout = errors.New("等待 Mac 文件传输响应超时")
)

func newFileTransferManager(sender fileCopySender, uploadDir string, emit func(fileTransferView)) *fileTransferManager {
	m := &fileTransferManager{
		sender:    sender,
		uploadDir: uploadDir,
		emit:      emit,
		done:      make(chan struct{}),
		wake:      make(chan struct{}, 1),
		inboxWake: make(chan struct{}, 1),
	}
	go m.run()
	return m
}

func (m *fileTransferManager) close() {
	m.closeOnce.Do(func() { close(m.done) })
}

func (m *fileTransferManager) enqueue(job fileTransferJob) {
	select {
	case <-m.done:
		return
	default:
	}
	m.queueMu.Lock()
	m.queue = append(m.queue, job)
	m.queueMu.Unlock()
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *fileTransferManager) nextJob() (fileTransferJob, bool) {
	m.queueMu.Lock()
	defer m.queueMu.Unlock()
	if len(m.queue) == 0 {
		return fileTransferJob{}, false
	}
	job := m.queue[0]
	m.queue = m.queue[1:]
	return job, true
}

// deliver 由读 goroutine 调用，把本次 Update 里的 0x22 消息放进 inbox 并唤醒 worker。
func (m *fileTransferManager) deliver(msgs []session.FileCopyMessage) {
	if len(msgs) == 0 {
		return
	}
	select {
	case <-m.done:
		return
	default:
	}
	m.inboxMu.Lock()
	m.inbox = append(m.inbox, msgs...)
	m.inboxMu.Unlock()
	select {
	case m.inboxWake <- struct{}{}:
	default:
	}
}

func (m *fileTransferManager) clearInbox() {
	m.inboxMu.Lock()
	m.inbox = nil
	select {
	case <-m.inboxWake:
	default:
	}
	m.inboxMu.Unlock()
}

func (m *fileTransferManager) takeInbox() []session.FileCopyMessage {
	m.inboxMu.Lock()
	defer m.inboxMu.Unlock()
	msgs := m.inbox
	m.inbox = nil
	return msgs
}

func (m *fileTransferManager) waitMessages() ([]session.FileCopyMessage, error) {
	timer := time.NewTimer(fileTransferTimeout)
	defer timer.Stop()
	for {
		select {
		case <-m.done:
			return nil, errFileTransferClosed
		case <-m.inboxWake:
			if msgs := m.takeInbox(); len(msgs) > 0 {
				return msgs, nil
			}
		case <-timer.C:
			return nil, errFileTransferTimeout
		}
	}
}

// wait 等待下一批响应；超时后永久停用本会话后续文件传输。
func (m *fileTransferManager) wait() ([]session.FileCopyMessage, error) {
	msgs, err := m.waitMessages()
	if errors.Is(err, errFileTransferTimeout) {
		m.disabled = true
	}
	return msgs, err
}

func (m *fileTransferManager) emitView(view fileTransferView) {
	select {
	case <-m.done:
		return
	default:
	}
	m.emit(view)
}

func (m *fileTransferManager) run() {
	for {
		select {
		case <-m.done:
			return
		default:
		}
		job, ok := m.nextJob()
		if !ok {
			select {
			case <-m.done:
				return
			case <-m.wake:
			}
			continue
		}
		m.runJob(job)
	}
}

func (m *fileTransferManager) runJob(job fileTransferJob) {
	// 开始新任务前丢弃 inbox 里可能残留的陈旧消息。
	m.clearInbox()
	if m.disabled {
		m.emitView(fileTransferView{
			Name:    job.name,
			Message: locales.FileCopyDisabled(),
		})
		return
	}
	if m.sender == nil {
		m.emitView(fileTransferView{
			Name:    job.name,
			Message: locales.FileCopyUnsupported(),
		})
		return
	}
	if job.upload {
		m.runUpload(job)
		return
	}
	if view, ok := m.download(job); ok {
		m.emitView(view)
	}
}

func (m *fileTransferManager) send(msg session.FileCopyMessage) error {
	select {
	case <-m.done:
		return errFileTransferClosed
	default:
	}
	return m.sender.SendFileCopy(msg)
}

func (m *fileTransferManager) runUpload(job fileTransferJob) {
	name := job.name
	dest := path.Join(m.uploadDir, name)
	fail := func(percent int, started bool, message string) {
		m.emitView(fileTransferView{
			Name:        name,
			Destination: dest,
			Message:     message,
			Percent:     percent,
			Started:     started,
		})
	}
	preFail := func(message string) {
		m.emitView(fileTransferView{Name: name, Message: message})
	}
	f, err := os.Open(job.localPath)
	if err != nil {
		preFail(locales.UploadFailed(name, err.Error()))
		return
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		preFail(locales.UploadFailed(name, err.Error()))
		return
	}
	if !info.Mode().IsRegular() {
		preFail(locales.UploadNotRegular(job.localPath))
		return
	}
	size := info.Size()
	if size < 0 || size > math.MaxUint32 {
		preFail(locales.UploadFailed(name, locales.FileTooLarge()))
		return
	}
	start, err := session.NewFileCopyStartFileReceive(m.uploadDir)
	if err != nil {
		preFail(locales.UploadFailed(name, err.Error()))
		return
	}
	stat, err := session.NewFileCopyStat(size)
	if err != nil {
		preFail(locales.UploadFailed(name, err.Error()))
		return
	}
	attr, err := session.NewFileCopyAttributes(name, size)
	if err != nil {
		preFail(locales.UploadFailed(name, err.Error()))
		return
	}
	m.emitView(fileTransferView{
		Name:        name,
		Destination: dest,
		Message:     locales.UploadInProgress(),
		Percent:     0,
		Started:     true,
		Running:     true,
	})
	for _, msg := range []session.FileCopyMessage{start, stat, attr} {
		if err := m.send(msg); err != nil {
			if errors.Is(err, errFileTransferClosed) {
				return
			}
			m.disabled = true
			fail(0, true, locales.UploadFailed(name, err.Error()))
			return
		}
	}

	buf := make([]byte, session.FileCopyChunkSize)
	remaining := size
	lastPct := 0
	for remaining > 0 {
		want := int(min(int64(len(buf)), remaining))
		n, err := io.ReadFull(f, buf[:want])
		if err != nil {
			// 已发送文件头，中途读取失败无法安全复用会话传输。
			m.disabled = true
			fail(lastPct, true, locales.UploadFailed(name, err.Error()))
			return
		}
		data, err := session.NewFileCopyData(buf[:n])
		if err != nil {
			m.disabled = true
			fail(lastPct, true, locales.UploadFailed(name, err.Error()))
			return
		}
		if err := m.send(data); err != nil {
			if errors.Is(err, errFileTransferClosed) {
				return
			}
			m.disabled = true
			fail(lastPct, true, locales.UploadFailed(name, err.Error()))
			return
		}
		remaining -= int64(n)
		pct := 100
		if size > 0 {
			pct = int((size - remaining) * 100 / size)
		}
		if pct != lastPct {
			lastPct = pct
			m.emitView(fileTransferView{
				Name:        name,
				Destination: dest,
				Message:     locales.UploadInProgress(),
				Percent:     pct,
				Started:     true,
				Running:     true,
			})
		}
	}
	if err := m.send(session.NewFileCopyEnd()); err != nil {
		if errors.Is(err, errFileTransferClosed) {
			return
		}
		m.disabled = true
		fail(lastPct, true, locales.UploadFailed(name, err.Error()))
		return
	}
	m.emitView(fileTransferView{
		Name:        name,
		Destination: dest,
		Message:     locales.UploadWaitingConfirm(),
		Percent:     100,
		Started:     true,
		Running:     true,
	})

	for {
		msgs, err := m.wait()
		if err != nil {
			if errors.Is(err, errFileTransferClosed) {
				return
			}
			if errors.Is(err, errFileTransferTimeout) {
				fail(100, true, locales.UploadFailed(name, locales.FileCopyTimeout()))
				return
			}
			fail(100, true, locales.UploadFailed(name, err.Error()))
			return
		}
		for _, msg := range msgs {
			if msg.Kind != session.FileCopyKindStatus {
				continue
			}
			status := session.ParseFileCopyStatus(msg)
			if final, ok := status.SavedName(); ok {
				m.emitView(fileTransferView{
					Name:        name,
					Destination: path.Join(m.uploadDir, final),
					Message:     locales.UploadSuccess(name, final, m.uploadDir),
					Percent:     100,
					Started:     true,
				})
				return
			}
			reason := status.Warning
			if status.ErrorCode != 0 {
				reason = locales.FileCopyStatusError(int(status.ErrorCode))
			} else if reason == "" {
				reason = locales.FileCopyInvalidStatus()
			}
			fail(100, true, locales.UploadFailed(name, reason))
			return
		}
	}
}

// download 执行一次下载；终态视图在临时文件清理后由调用方发送。
func (m *fileTransferManager) download(job fileTransferJob) (fileTransferView, bool) {
	name := job.name
	dest := job.localPath
	lastPct := 0
	fail := func(started bool, message string) (fileTransferView, bool) {
		return fileTransferView{
			Name:        name,
			Destination: dest,
			Message:     message,
			Percent:     lastPct,
			Started:     started,
		}, true
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".ard-download-*")
	if err != nil {
		return fail(false, locales.DownloadFailed(name, err.Error()))
	}
	tmpPath := tmp.Name()
	removeTemp := true
	defer func() {
		if tmp != nil {
			_ = tmp.Close()
		}
		if removeTemp {
			_ = os.Remove(tmpPath)
		}
	}()

	start, err := session.NewFileCopyStartFileSend(job.remotePath)
	if err != nil {
		return fail(false, locales.DownloadFailed(name, err.Error()))
	}
	m.emitView(fileTransferView{
		Name:        name,
		Destination: dest,
		Message:     locales.DownloadInProgress(),
		Percent:     0,
		Started:     true,
		Running:     true,
	})
	if err := m.send(start); err != nil {
		if errors.Is(err, errFileTransferClosed) {
			return fileTransferView{}, false
		}
		m.disabled = true
		return fail(true, locales.DownloadFailed(name, err.Error()))
	}

	var (
		haveStat bool
		expected uint32
		written  int64
		firstErr string
		ended    bool
		endArg   uint32
	)
	for !ended {
		msgs, err := m.wait()
		if err != nil {
			if errors.Is(err, errFileTransferClosed) {
				return fileTransferView{}, false
			}
			if errors.Is(err, errFileTransferTimeout) {
				return fail(true, locales.DownloadFailed(name, locales.FileCopyTimeout()))
			}
			return fail(true, locales.DownloadFailed(name, err.Error()))
		}
		for _, msg := range msgs {
			switch msg.Kind {
			case session.FileCopyKindStat:
				size, perr := session.ParseFileCopyStat(msg)
				if perr != nil {
					if firstErr == "" {
						firstErr = locales.FileCopyBadStat()
					}
					continue
				}
				if !haveStat {
					haveStat = true
					expected = size
				}
			case session.FileCopyKindData:
				if firstErr != "" {
					continue // 已出错：丢弃数据，继续读到 End
				}
				if haveStat && written+int64(len(msg.Payload)) > int64(expected) {
					firstErr = locales.FileCopySizeExceeded()
					continue
				}
				n, werr := tmp.Write(msg.Payload)
				if werr != nil || n != len(msg.Payload) {
					if werr == nil {
						werr = errors.New("写入不完整")
					}
					firstErr = locales.FileCopyWriteFailed(werr.Error())
					continue
				}
				written += int64(n)
				if haveStat && expected > 0 {
					pct := min(100, int(written*100/int64(expected)))
					if pct != lastPct {
						lastPct = pct
						m.emitView(fileTransferView{
							Name:        name,
							Destination: dest,
							Message:     locales.DownloadInProgress(),
							Percent:     pct,
							Started:     true,
							Running:     true,
						})
					}
				}
			case session.FileCopyKindEnd:
				ended = true
				endArg = msg.Arg
			case session.FileCopyKindStatus:
				status := session.ParseFileCopyStatus(msg)
				if status.ErrorCode != 0 {
					reason := firstErr
					if reason == "" {
						reason = locales.FileCopyStatusError(int(status.ErrorCode))
					}
					return fail(true, locales.DownloadFailed(name, reason))
				}
			}
			if ended {
				break
			}
		}
	}

	if endArg != 0 {
		return fail(true, locales.DownloadFailed(name, locales.FileCopyEndError(int(endArg))))
	}
	if firstErr != "" {
		return fail(true, locales.DownloadFailed(name, firstErr))
	}
	if !haveStat {
		return fail(true, locales.DownloadFailed(name, locales.FileCopyNoStat()))
	}
	if written != int64(expected) {
		return fail(true, locales.DownloadFailed(name, locales.FileCopySizeMismatch(int(expected), int(written))))
	}
	if err := tmp.Close(); err != nil {
		tmp = nil
		return fail(true, locales.DownloadFailed(name, err.Error()))
	}
	tmp = nil
	if err := os.Rename(tmpPath, dest); err != nil {
		return fail(true, locales.DownloadFailed(name, err.Error()))
	}
	removeTemp = false
	return fileTransferView{
		Name:        name,
		Destination: dest,
		Message:     locales.DownloadSuccess(dest),
		Percent:     100,
		Started:     true,
	}, true
}

// startUpload 在主线程校验整批本地文件并逐文件入队；任一文件校验失败则整批拒绝。
func (a *fileTransfers) startUpload(paths []string) {
	if a.closed || len(paths) == 0 {
		return
	}
	if _, ok := fileTransferSupported(a.remote); !ok {
		a.applyFileTransferView(fileTransferView{Message: locales.FileCopyUnsupported()})
		return
	}
	jobs := make([]fileTransferJob, 0, len(paths))
	for _, p := range paths {
		name := filepath.Base(p)
		if !session.ValidFileCopyName(name) {
			a.applyFileTransferView(fileTransferView{
				Name:    name,
				Message: locales.UploadFailed(name, locales.InvalidFileName()),
			})
			return
		}
		info, err := os.Stat(p)
		if err != nil {
			a.applyFileTransferView(fileTransferView{
				Name:    name,
				Message: locales.UploadFailed(name, err.Error()),
			})
			return
		}
		if !info.Mode().IsRegular() {
			a.applyFileTransferView(fileTransferView{
				Name:    name,
				Message: locales.UploadNotRegular(p),
			})
			return
		}
		jobs = append(jobs, fileTransferJob{upload: true, localPath: p, name: name})
	}
	for _, job := range jobs {
		a.enqueue(job)
	}
}

// startDownload 在主线程把已校验的下载任务入队。
func (a *fileTransfers) startDownload(remotePath, dest string) {
	if a.closed || dest == "" {
		return
	}
	base, msg := checkDownloadRemotePath(remotePath)
	if msg != "" {
		a.applyFileTransferView(fileTransferView{
			Name:        path.Base(remotePath),
			Destination: dest,
			Message:     locales.DownloadFailed(path.Base(remotePath), msg),
		})
		return
	}
	if _, ok := fileTransferSupported(a.remote); !ok {
		a.applyFileTransferView(fileTransferView{
			Name:        base,
			Destination: dest,
			Message:     locales.FileCopyUnsupported(),
		})
		return
	}
	a.enqueue(fileTransferJob{remotePath: remotePath, localPath: dest, name: base})
}

// bindFileDrop 把画面元素接到拖拽上传：悬停更新提示，放下时在主线程校验并入队。
func (a *activeSession) bindFileDrop() {
	a.img.OnFileDrop(func(files []string) {
		a.dragOver.Set(false)
		if a.closed {
			return
		}
		a.startUpload(files)
	})
	a.img.OnFileDragOver(func(over bool) {
		if a.closed {
			return
		}
		a.dragOver.Set(over)
	})
}

// fileMenuButton 是顶栏的“文件”菜单：上传本地文件，或下载 Mac 文件。
func (a *activeSession) fileMenuButton(c *ui.Context) {
	a.view.menuButton(locales.MenuFile(), func(m *ui.Menu) {
		m.Item(locales.UploadFiles()).OnClick(func() {
			a.img.Focus()
			a.chooseUpload(c)
		})
		m.Item(locales.DownloadFile()).OnClick(func() {
			a.img.Focus()
			a.openDownload()
		})
	})
}

func (a *fileTransfers) chooseUpload(c *ui.Context) {
	if a.closed || (a.home && a.choosing.Peek()) {
		return
	}
	if _, ok := fileTransferSupported(a.remote); !ok {
		a.applyFileTransferView(fileTransferView{Message: locales.FileCopyUnsupported()})
		return
	}
	a.choosing.Set(true)
	choose := openFilesDialog
	go func() {
		paths, err := choose()
		c.Post(func() {
			if a.closed {
				return
			}
			a.choosing.Set(false)
			if err != nil {
				a.applyFileTransferView(fileTransferView{Message: locales.FileOpenDialogFailed(err.Error())})
				return
			}
			a.startUpload(paths)
		})
	}()
}

func (a *fileTransfers) openDownload() {
	if a.closed || (a.home && a.choosing.Peek()) {
		return
	}
	if _, ok := fileTransferSupported(a.remote); !ok {
		a.applyFileTransferView(fileTransferView{Message: locales.FileCopyUnsupported()})
		return
	}
	a.downloadPath.Set("")
	a.downloadErr.Set("")
	a.downloadOpen.Set(true)
}

// submitDownload 在下载对话框确认时校验 Mac 路径；合法后关闭对话框并后台选择保存位置。
func (a *fileTransfers) submitDownload(c *ui.Context) {
	if a.closed || (a.home && a.choosing.Peek()) {
		return
	}
	remotePath := a.downloadPath.Peek()
	base, msg := checkDownloadRemotePath(remotePath)
	if msg != "" {
		a.downloadErr.Set(msg)
		return
	}
	a.downloadErr.Set("")
	a.downloadOpen.Set(false)
	a.choosing.Set(true)
	save := saveFileDialog
	go func() {
		dest, err := save(base)
		c.Post(func() {
			if a.closed {
				return
			}
			a.choosing.Set(false)
			if err != nil {
				a.applyFileTransferView(fileTransferView{
					Name:    base,
					Message: locales.DownloadFailed(base, err.Error()),
				})
				return
			}
			if dest == "" {
				return // 取消不动作
			}
			a.startDownload(remotePath, dest)
		})
	}()
}

// downloadDialog 构建设备会话内的下载对话框：输入并校验 Mac 文件路径。
func (a *fileTransfers) downloadDialog(c *ui.Context, panel ui.Element) {
	panel.Label(locales.DownloadDialogTitle()).Style(s.Width(420), s.Gap(8))
	ui.Text(locales.DownloadDialogTitle()).Style(s.FontWeight(s.Bold))
	a.downloadFields(c)
}

func (a *fileTransfers) downloadFields(c *ui.Context) {
	field := ui.TextInput(a.downloadPath).Placeholder(locales.DownloadPathLabel()).
		OnSubmit(func() { a.submitDownload(c) }).Label(locales.DownloadPathLabel())
	if a.home {
		field.Focus()
	}
	ui.Show(func() bool { return a.downloadErr.Get() != "" }, func() {
		ui.Text(a.downloadErr).Style(s.TextColor(s.Palette.Danger))
	})
	ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
		ui.Button(locales.Cancel()).OnClick(func() {
			a.downloadErr.Set("")
			a.downloadOpen.Set(false)
		})
		ui.PrimaryButton(locales.DownloadAction()).OnClick(func() { a.submitDownload(c) })
	})
}

// fileTransferDialog 构建文件传输进度/结果弹窗：文件名、进度条、状态和保存地址。
func (a *fileTransfers) fileTransferDialog(c *ui.Context, panel ui.Element) {
	panel.Label(locales.FileTransferTitle()).Style(s.Width(420), s.Gap(8))
	ui.Text(locales.FileTransferTitle()).Style(s.FontWeight(s.Bold))
	a.transferDetails()
	ui.Row().Style(s.Gap(8), s.Justify(s.End)).Children(func() {
		ui.Button(locales.UploadFiles()).Disabled(a.choosing).OnClick(func() { a.chooseUpload(c) })
		ui.Button(locales.DownloadFile()).OnClick(func() { a.fileTransferOpen.Set(false); a.openDownload() })
		a.closeButton()
	})
}

func (a *fileTransfers) closeButton() {
	ui.Button(locales.Close()).OnClick(func() { a.fileTransferOpen.Set(false) })
}

func (a *fileTransfers) transferDetails() {
	ui.Show(func() bool { return a.fileTransfer.Get().Name != "" }, func() {
		ui.Text(func() string { return a.fileTransfer.Get().Name }).Style(s.FontWeight(s.Bold), s.BreakAll(true), s.Width(s.Fill))
	})
	ui.Show(func() bool { return a.fileTransfer.Get().Started }, func() {
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.ProgressBar(func() float64 {
				return float64(a.fileTransfer.Get().Percent) / 100
			}).Label(locales.TransferProgressLabel()).Style(s.Grow(1), s.MinWidth(0))
			ui.Text(func() string {
				return fmt.Sprintf("%d%%", a.fileTransfer.Get().Percent)
			})
		})
	})
	ui.Text(func() string { return a.fileTransfer.Get().Message }).Style(s.BreakAll(true), s.Width(s.Fill))
	ui.Show(func() bool { return a.fileTransfer.Get().Destination != "" }, func() {
		ui.Text(func() string {
			return locales.SaveLocation(a.fileTransfer.Get().Destination)
		}).Style(s.BreakAll(true), s.Width(s.Fill))
	})
}
