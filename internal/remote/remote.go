// Package remote 建立到 Mac 的 TCP 连接并完成认证，不依赖 mygo。
package remote

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/rehtt/ard/internal/session"
	"github.com/rehtt/ard/internal/tcpinfo"
)

// Conn 是已建立的会话，Close 同时关闭底层连接。
type Conn struct {
	*session.Session
	conn net.Conn
}

func (c *Conn) Close() error { return c.conn.Close() }

func (c *Conn) RTT() (time.Duration, bool) { return tcpinfo.RTT(c.conn) }

// Dial 连接 host:port 并完成握手、认证和会话建立。ctx 取消时关闭连接，使阻塞的读写尽快返回。
// 错误信息不包含密码。
func Dial(ctx context.Context, host string, port int, user, password string) (*Conn, error) {
	address := net.JoinHostPort(host, strconv.Itoa(port))
	d := net.Dialer{Timeout: 10 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		stop()
		_ = conn.Close()
		return nil, fmt.Errorf("设置超时：%w", err)
	}
	sess, err := session.Connect(conn, user, password)
	if err == nil {
		err = conn.SetDeadline(time.Time{})
	}
	if err != nil {
		stop()
		_ = conn.Close()
		return nil, err
	}
	if !stop() {
		// ctx 已取消，连接已被关闭。
		return nil, ctx.Err()
	}
	return &Conn{Session: sess, conn: conn}, nil
}
