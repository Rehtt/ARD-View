package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"math"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/rehtt/ard/internal/auth/rsa1"
	"github.com/rehtt/ard/internal/rfb"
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
	timeout := flag.Duration("timeout", 10*time.Second, "连接和握手各自的超时；登录模式总超时为此值的 3 倍")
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
	address := net.JoinHostPort(*host, strconv.Itoa(*port))
	dialer := net.Dialer{Timeout: *timeout}
	if *user != "" {
		// PBKDF2 和 4096 位群运算需要时间；登录时连接、握手和认证共用一个截止时间。
		if *timeout > math.MaxInt64/3 {
			return errors.New("登录模式下 -timeout 过大")
		}
		dialer = net.Dialer{Deadline: time.Now().Add(3 * *timeout)}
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
