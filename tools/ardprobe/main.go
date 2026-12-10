package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/rehtt/ard/internal/rfb"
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
	timeout := flag.Duration("timeout", 10*time.Second, "连接和握手各自的超时")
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
	conn, err := net.DialTimeout("tcp", address, *timeout)
	if err != nil {
		return fmt.Errorf("连接 %s：%w", address, err)
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("关闭连接：%w", closeErr)
		}
	}()
	if err := conn.SetDeadline(time.Now().Add(*timeout)); err != nil {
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
	return nil
}
