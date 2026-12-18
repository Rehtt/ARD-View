package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"math"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Rehtt/ard-view/internal/auth/rsa1"
	"github.com/Rehtt/ard-view/internal/hpmedia"
	"github.com/Rehtt/ard-view/internal/rfb"
	"github.com/Rehtt/ard-view/internal/session"
	"golang.org/x/term"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() (err error) {
	host := flag.String("host", "", "Mac 的主机名或 IP 地址（必填）")
	port := flag.Int("port", 5900, "Mac 屏幕共享端口")
	user := flag.String("user", "", "测试类型 33 登录的用户名；留空仅列出认证类型")
	snapshot := flag.String("snapshot", "", "登录后把第一帧画面保存为该 PNG 文件（需要 -user）")
	pasteboard := flag.Duration("pasteboard", 0, "登录后监听 Mac 剪贴板的时长（需要 -user，与 -snapshot、-hp、-adaptive、-click 互斥）")
	pasteboardDump := flag.String("pasteboard-dump", "", "把剪贴板 flavor 数据写入指定目录（需要 -pasteboard）。内容可能含隐私，建议放在 build/ 下，不要提交")
	pasteboardSend := flag.String("pasteboard-send", "", "连接后把指定 PNG 文件发送到 Mac 剪贴板（需要 -pasteboard，与 -pasteboard-send-fileurl 互斥）")
	pasteboardSendFileURL := flag.Bool("pasteboard-send-fileurl", false, "连接后把单个固定 file URL 发送到 Mac 剪贴板，用于验证 Finder Cmd+V（需要 -pasteboard 和 -user，与 -pasteboard-send 互斥）")
	filecopyProbe := flag.Bool("filecopy-probe", false, "正常登录后验证 0x22 文件传输（只测固定临时文件，需要 -user，与其他 -filecopy-* 及 -snapshot、-pasteboard、-hp、-adaptive、-click 互斥）")
	filecopyReadOnly := flag.Bool("filecopy-read-only", false, "正常登录后只读测试 0x22：读取固定临时文件并打印大小、哈希和内容摘要（需要 -user，与其他 -filecopy-* 及 -snapshot、-pasteboard、-hp、-adaptive、-click 互斥）")
	filecopyOverwrite := flag.Bool("filecopy-overwrite", false, "正常登录后连续两次上传同名固定临时文件，验证 0x22 防覆盖命名并回读校验（需要 -user，与其他 -filecopy-* 及 -snapshot、-pasteboard、-hp、-adaptive、-click 互斥）")
	filecopyMkdir := flag.Bool("filecopy-mkdir", false, "正常登录后验证 0x22 能否创建固定临时目录并上传回读 child.txt（需要 -user，与其他 -filecopy-* 及 -snapshot、-pasteboard、-hp、-adaptive、-click 互斥）")
	filecopyTimeout := flag.Duration("filecopy-timeout", 10*time.Second, "-filecopy-probe/-filecopy-read-only/-filecopy-overwrite/-filecopy-mkdir 等待文件传输响应/结束的时长")
	var click *image.Point
	flag.Func("click", "在帧缓冲像素坐标 x,y 单击左键，再保存第二帧（需要 -snapshot）", func(value string) error {
		x, y, ok := strings.Cut(value, ",")
		px, errX := strconv.Atoi(x)
		py, errY := strconv.Atoi(y)
		if !ok || errX != nil || errY != nil {
			return errors.New("-click 格式必须为 整数,整数")
		}
		click = &image.Point{X: px, Y: py}
		return nil
	})
	adaptive := flag.Bool("adaptive", false, "请求 Adaptive（0x3f3）有损画面（需要 -snapshot）")
	hp := flag.Bool("hp", false, "协商高性能模式并探测 UDP+SRTP 视频包是否通过认证（需要 -user，与 -snapshot 互斥）")
	hpCodec := flag.String("hp-codec", "h264", "-hp 的视频编码：hevc 或 h264")
	hpWait := flag.Duration("hp-wait", 20*time.Second, "-hp 的总时长上限")
	hpDump := flag.String("hp-dump", "", "把 -hp-codec 指定的视频码流（H.264 或 HEVC）写成 Annex B 文件（需要 -hp）")
	hpFrames := flag.Int("hp-frames", 60, "-hp-dump 写满多少帧就结束")
	hpAudioDump := flag.String("hp-audio-dump", "", "把音频 RTP 解密负载按 u16 大端长度+负载写入文件并打印格式统计（需要 -hp）。含 Mac 的系统声音，建议放在 build/ 下，不要提交")
	hpAudioUnits := flag.Int("hp-audio-units", 500, "-hp-audio-dump 收满多少个单元就结束（约 100 个/秒）")
	timeout := flag.Duration("timeout", 10*time.Second, "连接和握手各自的超时；登录总超时为此值的 3 倍，-snapshot 为 6 倍，-click 为 9 倍")
	flag.Parse()
	if err := checkPasteboardFlags(*pasteboard, *pasteboardDump, *pasteboardSend, *pasteboardSendFileURL, *user, *snapshot, *hp, *adaptive, click != nil); err != nil {
		return err
	}
	if err := checkFileCopyFlags(*filecopyReadOnly, *filecopyProbe, *filecopyOverwrite, *filecopyMkdir, *filecopyTimeout, *user, *snapshot, *pasteboard, *hp, *adaptive, click != nil); err != nil {
		return err
	}
	if *adaptive && *snapshot == "" {
		return errors.New("-adaptive 必须同时指定 -snapshot")
	}
	if click != nil && *snapshot == "" {
		return errors.New("-click 必须同时指定 -snapshot")
	}
	if *hp && (*user == "" || *snapshot != "" || *adaptive || click != nil) {
		return errors.New("-hp 需要 -user，且不能与 -snapshot、-adaptive、-click 同用")
	}
	if *hp && *hpWait <= 0 {
		return errors.New("-hp-wait 必须大于零")
	}
	if err := checkDump(*hp, *hpDump, *hpCodec, *hpFrames); err != nil {
		return err
	}
	if err := checkAudioDump(*hp, *hpAudioDump, *hpAudioUnits); err != nil {
		return err
	}
	if *host == "" {
		return errors.New("必须指定 -host")
	}
	if *port < 1 || *port > 65535 {
		return errors.New("-port 必须在 1 到 65535 之间")
	}
	if *timeout <= 0 {
		return errors.New("-timeout 必须大于零")
	}
	if *snapshot != "" && *user == "" {
		return errors.New("-snapshot 必须同时指定 -user")
	}
	address := net.JoinHostPort(*host, strconv.Itoa(*port))
	dialer := net.Dialer{Timeout: *timeout}
	if *user != "" {
		// PBKDF2 和 4096 位群运算需要时间；登录时连接、握手和认证共用一个截止时间。
		factor := time.Duration(3)
		if click != nil {
			factor = 9
		} else if *snapshot != "" {
			factor = 6
		}
		if *timeout > math.MaxInt64/factor {
			return errors.New("登录模式下 -timeout 过大")
		}
		dialer = net.Dialer{Deadline: time.Now().Add(factor * *timeout)}
	}
	conn, err := dialer.Dial("tcp", address)
	if err != nil {
		return fmt.Errorf("连接 %s：%w", address, err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("关闭连接：%w", closeErr)
		}
	}()
	deadline := dialer.Deadline
	if deadline.IsZero() {
		deadline = time.Now().Add(*timeout)
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return fmt.Errorf("设置握手超时：%w", err)
	}
	if *hp {
		return probeHP(conn, *user, *hpCodec, *hpWait, *hpDump, *hpFrames, *hpAudioDump, *hpAudioUnits)
	}
	if *pasteboard > 0 {
		return probePasteboard(conn, *user, *pasteboard, *pasteboardDump, *pasteboardSend, *pasteboardSendFileURL, os.Stdout)
	}
	if *filecopyReadOnly {
		return probeFileCopyReadOnly(conn, *user, *filecopyTimeout, os.Stdout)
	}
	if *filecopyProbe {
		return probeFileCopy(conn, *user, *filecopyTimeout, os.Stdout)
	}
	if *filecopyOverwrite {
		return probeFileCopyOverwrite(conn, *user, *filecopyTimeout, os.Stdout)
	}
	if *filecopyMkdir {
		return probeFileCopyMkdir(conn, *user, *filecopyTimeout, os.Stdout)
	}
	if *snapshot != "" {
		password, err := readPassword()
		if err != nil {
			return err
		}
		rd := &countReader{Conn: conn}
		sess, err := session.ConnectWith(rd, *user, password, session.Options{Adaptive: *adaptive})
		if err != nil {
			return err
		}
		loginBytes := rd.n.Load()
		diag := &diagnostics{out: os.Stdout}
		err = takeSnapshot(sess, *snapshot, diag, rd, loginBytes)
		if err == nil && click != nil {
			err = clickAndSnapshot(sess, conn, deadline, *snapshot, *click, diag)
		}
		_, summaryErr := fmt.Fprintf(diag.out, "心跳共 %d 次\n", diag.heartbeats)
		return errors.Join(err, summaryErr)
	}
	types, err := rfb.Handshake(conn)
	if err != nil {
		return err
	}
	for _, securityType := range types {
		if _, err := fmt.Printf("%d  %s\n", securityType, rfb.SecurityTypeName(securityType)); err != nil {
			return err
		}
	}
	if *user == "" {
		return nil
	}
	if bytes.IndexByte(types, rfb.SecurityAppleRSA) < 0 {
		return errors.New("服务端未提供认证类型 33")
	}
	password, err := readPassword()
	if err != nil {
		return err
	}
	result, err := rsa1.Authenticate(conn, *user, password)
	if err != nil {
		return err
	}
	_, err = fmt.Printf("认证成功（类型 33）\n服务端 RSA 公钥 SHA-256：%x\n", result.ServerKeySHA256)
	return err
}

// countReader 累计从连接读到的字节数，只包装 Read。
type countReader struct {
	net.Conn
	n atomic.Uint64
}

func (r *countReader) Read(p []byte) (int, error) {
	n, err := r.Conn.Read(p)
	r.n.Add(uint64(n))
	return n, err
}

// takeSnapshot 读取画面更新，覆盖率达到 100% 或首次收到像素后 5 秒，就保存 PNG。
// 连接超时时，如果已经收到过像素，仍会保存已有内容。
// 保存后另起一行输出累计收到的字节数；loginBytes 是登录完成时的计数。
func takeSnapshot(sess *session.Session, filename string, diag *diagnostics, rd *countReader, loginBytes uint64) error {
	info := sess.ServerInit()
	if _, err := fmt.Printf("ServerInit：%d×%d，名字 %s，flags 0x%x\n", info.Width, info.Height, info.Name, info.Flags); err != nil {
		return err
	}
	start := time.Now()
	var firstPixels time.Time
	var written []bool
	var covered int
	save := func() error {
		fb := sess.Framebuffer()
		b := fb.Bounds()
		if err := savePNG(filename, fb); err != nil {
			return err
		}
		percent := 100 * float64(covered) / float64(len(written))
		_, err := fmt.Printf("已保存 %s：%d×%d，覆盖 %.1f%%，用时 %.1fs\n", filename, b.Dx(), b.Dy(), percent, time.Since(start).Seconds())
		return err
	}
	for {
		update, err := sess.ReadUpdate()
		if err != nil {
			if covered > 0 {
				if saveErr := save(); saveErr != nil {
					return saveErr
				}
			}
			return err
		}
		if err := diag.printUpdate(update); err != nil {
			return err
		}
		fb := sess.Framebuffer()
		b := fb.Bounds()
		if update.Resized || written == nil {
			written = make([]bool, b.Dx()*b.Dy())
			covered = 0
		}
		for _, r := range update.Rects {
			r = r.Intersect(b)
			for y := r.Min.Y; y < r.Max.Y; y++ {
				for x := r.Min.X; x < r.Max.X; x++ {
					if i := y*b.Dx() + x; !written[i] {
						written[i] = true
						covered++
					}
				}
			}
		}
		if covered > 0 && firstPixels.IsZero() {
			firstPixels = time.Now()
		}
		if covered == len(written) || (covered > 0 && time.Since(firstPixels) >= 5*time.Second) {
			return save()
		}
	}
}

func savePNG(filename string, fb *image.RGBA) error {
	file, err := os.Create(filename)
	if err != nil {
		return err
	}
	if err := png.Encode(file, fb); err != nil {
		_ = file.Close()
		return fmt.Errorf("编码 PNG：%w", err)
	}
	return file.Close()
}

func clickAndSnapshot(sess *session.Session, conn net.Conn, deadline time.Time, filename string, click image.Point, diag *diagnostics) error {
	fb := sess.Framebuffer()
	before := image.NewRGBA(fb.Bounds())
	copy(before.Pix, fb.Pix)
	for step, mask := range [...]uint8{0, session.ButtonLeft, 0} {
		if step > 0 {
			time.Sleep(50 * time.Millisecond)
		}
		action := [...]string{"移动", "按下", "抬起"}[step]
		if _, err := fmt.Fprintf(diag.out, "发送指针 %s %v\n", action, click); err != nil {
			return err
		}
		if err := sess.SendPointer(mask, click.X, click.Y); err != nil {
			return err
		}
	}
	lastCursor, err := readClickUpdates(sess.ReadUpdate, conn, deadline, diag)
	if err != nil {
		return err
	}
	after := sess.Framebuffer()
	afterName := strings.TrimSuffix(filename, ".png") + "-after.png"
	if err := savePNG(afterName, after); err != nil {
		return err
	}
	if _, err := fmt.Printf("已保存 %s\n", afterName); err != nil {
		return err
	}
	oldSize, newSize := before.Bounds().Size(), after.Bounds().Size()
	if oldSize != newSize {
		_, err = fmt.Printf("点击 %v 后：帧缓冲尺寸从 %d×%d 变为 %d×%d，不比较像素\n", click, oldSize.X, oldSize.Y, newSize.X, newSize.Y)
	} else {
		count, area := changedPixels(before, after)
		percent := 100 * float64(count) / float64(oldSize.X*oldSize.Y)
		_, err = fmt.Printf("点击 %v 后：变化像素 %d 个（占 %.2f%%），变化区域 %v\n", click, count, percent, area)
	}
	if err != nil {
		return err
	}
	position := "无"
	if lastCursor != nil {
		position = lastCursor.String()
	}
	_, err = fmt.Fprintf(diag.out, "点击后 Mac 回报的光标位置：%s\n", position)
	return err
}

func readClickUpdates(readUpdate func() (session.Update, error), conn net.Conn, overall time.Time, diag *diagnostics) (*image.Point, error) {
	stop := time.Now().Add(8 * time.Second)
	if overall.Before(stop) {
		stop = overall
	}
	if err := conn.SetDeadline(stop); err != nil {
		return nil, err
	}
	var lastCursor *image.Point
	sawPixels := false
	for time.Now().Before(stop) {
		update, err := readUpdate()
		if errors.Is(err, os.ErrDeadlineExceeded) {
			break
		}
		if err != nil {
			return nil, err
		}
		if err := diag.printUpdate(update); err != nil {
			return nil, err
		}
		if update.CursorPos != nil {
			lastCursor = update.CursorPos
		}
		if !sawPixels && len(update.Rects) > 0 {
			sawPixels = true
			if settle := time.Now().Add(2 * time.Second); settle.Before(stop) {
				stop = settle
				if err := conn.SetDeadline(stop); err != nil {
					return nil, err
				}
			}
		}
	}
	if stop.Equal(overall) {
		return nil, fmt.Errorf("等待点击后画面超过整体时限：%w", os.ErrDeadlineExceeded)
	}
	return lastCursor, nil
}

func changedPixels(before, after *image.RGBA) (int, image.Rectangle) {
	var count int
	var area image.Rectangle
	bounds := before.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if before.RGBAAt(x, y) != after.RGBAAt(x, y) {
				count++
				area = area.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return count, area
}

func readPassword() (string, error) {
	if password := os.Getenv("ARD_PASSWORD"); password != "" {
		return password, nil
	}
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", errors.New("标准输入不是终端，请设置 ARD_PASSWORD")
	}
	if _, err := fmt.Fprint(os.Stderr, "密码："); err != nil {
		return "", err
	}
	password, err := term.ReadPassword(fd)
	_, _ = fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", fmt.Errorf("读取终端密码：%w", err)
	}
	defer clear(password)
	return string(password), nil
}

// probeHP 登录后协商高性能模式，探测视频包能否通过 SRTP 认证。
func probeHP(conn net.Conn, user, codecName string, wait time.Duration, dumpPath string, dumpMax int, audioPath string, audioMax int) error {
	var codec hpmedia.Codec
	switch codecName {
	case "h264":
		codec = hpmedia.H264
	case "hevc":
		codec = hpmedia.HEVC
	default:
		return errors.New("-hp-codec 只能是 hevc 或 h264")
	}
	remote, err := hpRemoteIP(conn)
	if err != nil {
		return err
	}
	password, err := readPassword()
	if err != nil {
		return err
	}
	sess, err := session.ConnectWith(conn, user, password, session.Options{HighPerformance: true})
	if err != nil {
		return err
	}
	// 登录用的截止时间到此为止，之后由 -hp-wait 管总时长（留出余量，由 runHP 主动中断）。
	if err := conn.SetDeadline(time.Now().Add(wait + 5*time.Second)); err != nil {
		return err
	}
	return runHP(hpIO{
		read:       sess.ReadUpdate,
		sendConfig: sess.SendMediaConfiguration,
		interrupt:  func() { _ = conn.SetDeadline(time.Now()) },
	}, hpOptions{codec: codec, wait: wait, remoteIP: remote, passRTP: 30, dumpPath: dumpPath, dumpMax: dumpMax, audioDumpPath: audioPath, audioMax: audioMax}, os.Stdout)
}
