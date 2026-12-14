// Package remote 建立到 Mac 的 TCP 连接并完成认证，不依赖 mygo。
package remote

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/Rehtt/ard-view/internal/hpmedia"
	"github.com/Rehtt/ard-view/internal/hpstream"
	"github.com/Rehtt/ard-view/internal/session"
	"github.com/Rehtt/ard-view/internal/tcpinfo"
)

// UI 还没给出窗口尺寸时的兜底：高性能会话首个应答后请求的显示尺寸（像素，1x）。
const (
	hpResizeWidth  = 1920
	hpResizeHeight = 1080
)

// Conn 是已建立的会话，Close 同时关闭底层连接。
type Conn struct {
	*session.Session
	conn net.Conn
	rd   *countReader
	// stream 只在高性能会话里非空。
	stream *hpstream.Stream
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

// BytesRead 返回累计收到的字节数，单调递增。TCP 计数含认证阶段，高性能会话另计 UDP 媒体流字节。
func (c *Conn) BytesRead() (uint64, bool) {
	bytesRead := c.rd.n.Load()
	if c.stream != nil {
		bytesRead += c.stream.Stats().Bytes
	}
	return bytesRead, true
}

// Close 先关 TCP，再停媒体流，返回第一个错误。
func (c *Conn) Close() error {
	err := c.conn.Close()
	if c.stream != nil {
		if e := c.stream.Close(); err == nil {
			err = e
		}
	}
	return err
}

// ReadUpdate 读一条服务端更新。高性能会话里先交给媒体流处理（出错就作为读错误返回），
// 再清掉帧缓冲相关字段：这种会话的帧缓冲是空白的，不能盖住解码出来的画面。
func (c *Conn) ReadUpdate() (session.Update, error) {
	u, err := c.Session.ReadUpdate()
	if err != nil || c.stream == nil {
		return u, err
	}
	if err := c.stream.Feed(u); err != nil {
		return session.Update{}, err
	}
	return clearFramebuffer(u), nil
}

// clearFramebuffer 去掉更新里的矩形和尺寸变化标记。
func clearFramebuffer(u session.Update) session.Update {
	u.Rects, u.Resized = nil, false
	return u
}

// Video 返回高性能会话的访问单元 channel；标准会话返回 nil。
func (c *Conn) Video() <-chan hpmedia.AccessUnit {
	if c.stream == nil {
		return nil
	}
	return c.stream.Video()
}

// Audio 返回高性能会话的音频单元 channel；标准会话返回 nil。
func (c *Conn) Audio() <-chan hpstream.AudioUnit {
	if c.stream == nil {
		return nil
	}
	return c.stream.Audio()
}

// HPStats 返回高性能会话的媒体流计数；标准会话返回 false。
func (c *Conn) HPStats() (hpstream.Stats, bool) {
	if c.stream == nil {
		return hpstream.Stats{}, false
	}
	return c.stream.Stats(), true
}

// RequestKeyframe 请求 Mac 发关键帧；标准会话里什么也不做。
func (c *Conn) RequestKeyframe() {
	if c.stream != nil {
		c.stream.RequestKeyframe()
	}
}

// ResizeDisplay 请求高性能会话把 Mac 输出改成 w×h（像素，1x）；标准会话什么也不做。
func (c *Conn) ResizeDisplay(w, h int) error {
	if c.stream == nil {
		return nil
	}
	return c.stream.Resize(w, h)
}

// hpRemoteIP 取 TCP 连接对端的 IPv4 地址；媒体流只在 IPv4 上监听。
func hpRemoteIP(conn net.Conn) (netip.Addr, error) {
	tcp, ok := conn.RemoteAddr().(*net.TCPAddr)
	if ok {
		if ip, ok := netip.AddrFromSlice(tcp.IP); ok && ip.Unmap().Is4() {
			return ip.Unmap(), nil
		}
	}
	return netip.Addr{}, errors.New("高性能模式只支持 IPv4 地址")
}

func (c *Conn) RTT() (time.Duration, bool) { return tcpinfo.RTT(c.conn) }

// Dial 连接 host:port 并完成握手、认证和会话建立。ctx 取消时关闭连接，使阻塞的读写尽快返回。
// 错误信息不包含密码。
func Dial(ctx context.Context, host string, port int, user, password string) (*Conn, error) {
	return DialWith(ctx, host, port, user, password, session.Options{})
}

// DialWith 与 Dial 相同，但可以指定会话选项。
func DialWith(ctx context.Context, host string, port int, user, password string, opts session.Options) (*Conn, error) {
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
	var ip netip.Addr
	if opts.HighPerformance {
		var err error
		if ip, err = hpRemoteIP(conn); err != nil {
			stop()
			_ = conn.Close()
			return nil, err
		}
	}
	rd := &countReader{Conn: conn}
	sess, err := session.ConnectWith(rd, user, password, opts)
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
	c := &Conn{Session: sess, conn: conn, rd: rd}
	if opts.HighPerformance {
		if c.stream, err = hpstream.New(hpstream.Config{
			Remote: ip, SendMedia: sess.SendMediaConfiguration, SendDisplay: sess.SendDisplayConfiguration,
			ResizeWidth: hpResizeWidth, ResizeHeight: hpResizeHeight,
		}); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	return c, nil
}
