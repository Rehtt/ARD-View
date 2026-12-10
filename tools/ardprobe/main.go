package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"image/png"
	"math"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/rehtt/ard/internal/auth/rsa1"
	"github.com/rehtt/ard/internal/rfb"
	"github.com/rehtt/ard/internal/session"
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
	snapshot := flag.String("snapshot", "", "登录后把第一帧画面保存为该 PNG 文件（需要 -user）；总超时为 -timeout 的 6 倍")
	timeout := flag.Duration("timeout", 10*time.Second, "连接和握手各自的超时；登录模式总超时为此值的 3 倍，-snapshot 为 6 倍")
	flag.Parse()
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
		if *snapshot != "" {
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
	if *snapshot != "" {
		password, err := readPassword()
		if err != nil {
			return err
		}
		sess, err := session.Connect(conn, *user, password)
		if err != nil {
			return err
		}
		return takeSnapshot(sess, *snapshot)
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

// takeSnapshot 读取画面更新，覆盖率达到 100% 或首次收到像素后 5 秒，就保存 PNG。
// 连接超时时，如果已经收到过像素，仍会保存已有内容。
func takeSnapshot(sess *session.Session, filename string) error {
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
		file, err := os.Create(filename)
		if err != nil {
			return err
		}
		if err := png.Encode(file, fb); err != nil {
			_ = file.Close()
			return fmt.Errorf("编码 PNG：%w", err)
		}
		if err := file.Close(); err != nil {
			return err
		}
		percent := 100 * float64(covered) / float64(len(written))
		_, err = fmt.Printf("已保存 %s：%d×%d，覆盖 %.1f%%，用时 %.1fs\n", filename, b.Dx(), b.Dy(), percent, time.Since(start).Seconds())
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
		if update.Layout != nil {
			if _, err := fmt.Printf("显示布局：%d×%d 点，%d×%d 像素\n", update.Layout.PointsWidth, update.Layout.PointsHeight, update.Layout.PixelWidth, update.Layout.PixelHeight); err != nil {
				return err
			}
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
