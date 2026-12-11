// Package hpstream 是高性能模式会话的媒体部分：协商状态机、两条 UDP 腿、
// RTCP 保活和 H.264 拆包。流程与 tools/ardprobe 在真机上验证过的一致。
//
// 本包不依赖 mygo，不打印也不记录密钥、0x1c 消息或码流内容。
package hpstream

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rehtt/ard/internal/hpmedia"
	"github.com/rehtt/ard/internal/session"
)

// videoQueue 是视频访问单元队列的容量。
const videoQueue = 8

// nalIDR 是 H.264 IDR 切片的 NAL 类型。
const nalIDR = 5

// Stats 是只读计数。
type Stats struct {
	Stage          string // 协商进度：等待布局、等待端口、已发 offer、已应答
	Offered        bool   // offer 已成功发出
	Datagrams      uint64 // 视频腿收到的数据报数（过滤来源地址之前）
	Foreign        uint64 // 视频腿来自其他地址的数据报数
	AuthFail       uint64 // 视频腿 RTP 认证失败数（含过旧）
	Units          uint64 // 成功投递进 Video channel 的访问单元数
	AudioDatagrams uint64 // 音频腿数据报数
	RTP            uint64 // 视频腿认证成功的 RTP 包数
	Lost           uint64 // 拆包器报告的丢包次数
	Overflow       uint64 // 队列溢出次数
	Bytes          uint64 // 两条腿累计收到的 UDP 字节数
	KeyReqs        uint64 // RequestKeyframe 的调用次数
}

// 协商阶段，单调递增。
const (
	stageLayout = iota
	stagePorts
	stageOffered
	stageAnswered
)

var stageNames = [...]string{"等待布局", "等待端口", "已发 offer", "已应答"}

// ErrMacRefused 表示 Mac 回了 message 3。
type ErrMacRefused struct{ Kind, Sub uint32 }

func (e ErrMacRefused) Error() string {
	return fmt.Sprintf("Mac 拒绝启动媒体流（message 3，错误码 %d/%d）", e.Kind, e.Sub)
}

// leg 是一条媒体腿（音频或视频）。
type leg struct {
	name string
	conn *net.UDPConn
	recv *hpmedia.Receiver // 只有视频腿认证 RTP；音频腿只保活，丢弃数据
	send *hpmedia.Sender
	ssrc uint32
	dest netip.AddrPort
}

// Stream 是一次高性能会话的媒体部分。
type Stream struct {
	remote netip.Addr
	send   func([]byte) error
	offers *hpmedia.Offers

	// 测试用：改写 RR/PLI 的目的地址（回环测试里对端端口就是本机端口）。
	dest func(port uint16) netip.AddrPort

	// 协商状态，只在 Feed 里访问（RFB 读 goroutine）。
	pixelW, pixelH        int
	haveLayout, havePorts bool
	audioPort, videoPort  uint16
	offered               bool

	mu     sync.Mutex // 保护 closed 和 legs
	closed bool
	legs   []*leg

	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	video     chan hpmedia.AccessUnit
	videoOnce sync.Once

	wantKey                             atomic.Bool
	firstSSRC                           atomic.Uint64 // 高位为 1 表示已知
	rtp, lost, overflow, bytes, keyReqs atomic.Uint64

	stage                                      atomic.Int32
	offerSent                                  atomic.Bool
	datagrams, foreign, authFail, units, audio atomic.Uint64
}

// advance 把协商阶段单调推进到 st。
func (s *Stream) advance(st int32) {
	for {
		cur := s.stage.Load()
		if cur >= st || s.stage.CompareAndSwap(cur, st) {
			return
		}
	}
}

// New 生成 offer 的密钥和 SSRC。remote 是 Mac 的 IPv4 地址；send 用来发 0x1c。不绑定端口。
func New(remote netip.Addr, send func([]byte) error) (*Stream, error) {
	offers, err := hpmedia.NewOffers(hpmedia.H264, 1, rand.Reader)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Stream{
		remote: remote.Unmap(), send: send, offers: offers,
		ctx: ctx, cancel: cancel, video: make(chan hpmedia.AccessUnit, videoQueue),
	}, nil
}

// Video 返回完整访问单元的有界 channel。Close 后、视频接收 goroutine 退出后关闭。
func (s *Stream) Video() <-chan hpmedia.AccessUnit { return s.video }

// RequestKeyframe 让发送 goroutine 尽快发 PLI（合并，最多每 500 ms 一次）。可从任意 goroutine 调用。
func (s *Stream) RequestKeyframe() {
	s.keyReqs.Add(1)
	s.wantKey.Store(true)
}

// Stats 返回当前计数。
func (s *Stream) Stats() Stats {
	return Stats{
		Stage: stageNames[s.stage.Load()], Offered: s.offerSent.Load(),
		Datagrams: s.datagrams.Load(), Foreign: s.foreign.Load(), AuthFail: s.authFail.Load(),
		Units: s.units.Load(), AudioDatagrams: s.audio.Load(),
		RTP: s.rtp.Load(), Lost: s.lost.Load(), Overflow: s.overflow.Load(), Bytes: s.bytes.Load(), KeyReqs: s.keyReqs.Load(),
	}
}

// Feed 处理一条服务端更新（只在 RFB 读 goroutine 里调用）。布局和端口到齐时：绑定两条腿、
// 启动接收和发送 goroutine、发送 offer，一次会话只做一次。Mac 回 message 3 时返回错误。
func (s *Stream) Feed(u session.Update) error {
	if l := u.Layout; l != nil && l.PixelWidth > 0 && l.PixelHeight > 0 {
		s.pixelW, s.pixelH, s.haveLayout = l.PixelWidth, l.PixelHeight, true
	}
	for _, r := range u.Media {
		switch r.Kind {
		case hpmedia.ReplyPorts:
			if !s.offered { // 已发过 offer 就忽略重复公告
				s.audioPort, s.videoPort, s.havePorts = r.AudioPort, r.VideoPort, true
			}
		case hpmedia.ReplyError:
			return ErrMacRefused{r.ErrKind, r.ErrSub}
		case hpmedia.ReplyAnswer:
			if s.offered {
				s.advance(stageAnswered)
			}
		}
	}
	if !s.offered {
		if !s.haveLayout {
			s.advance(stageLayout)
		} else if !s.havePorts {
			s.advance(stagePorts)
		}
	}
	if s.offered || !s.haveLayout || !s.havePorts {
		return nil
	}
	s.offered = true
	return s.start()
}

func (s *Stream) start() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	// 先绑定端口，再发 offer：Mac 收到 offer 后立刻开始发包。
	ak, vk := s.offers.AudioKeys(), s.offers.VideoKeys()
	audio, err := s.newLeg("音频", s.audioPort, ak.ServerToViewer, ak.ViewerToServer, s.offers.AudioSSRC(), false)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	video, err := s.newLeg("视频", s.videoPort, vk.ServerToViewer, vk.ViewerToServer, s.offers.VideoSSRC(), true)
	if err != nil {
		_ = audio.conn.Close()
		s.mu.Unlock()
		return err
	}
	msg, err := s.offers.Configuration(uint16(s.pixelW), uint16(s.pixelH))
	if err != nil {
		_ = audio.conn.Close()
		_ = video.conn.Close()
		s.mu.Unlock()
		return err
	}
	s.legs = []*leg{audio, video}
	s.wg.Add(2)
	go func() { defer s.wg.Done(); s.audioLoop(audio) }()
	go func() { defer s.wg.Done(); s.videoLoop(video) }()
	s.mu.Unlock()

	if err := s.send(msg); err != nil {
		return fmt.Errorf("发送 offer：%w", err)
	}
	s.offerSent.Store(true)
	s.advance(stageOffered)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.wg.Add(1)
		go func() { defer s.wg.Done(); s.sendLoop(audio, video) }()
	}
	return nil
}

func (s *Stream) newLeg(name string, port uint16, recvKey, sendKey [46]byte, ssrc uint32, auth bool) (*leg, error) {
	l := &leg{name: name, ssrc: ssrc, dest: netip.AddrPortFrom(s.remote, port)}
	if s.dest != nil {
		l.dest = s.dest(port)
	}
	var err error
	if auth {
		if l.recv, err = hpmedia.NewReceiver(recvKey); err != nil {
			return nil, err
		}
	}
	if l.send, err = hpmedia.NewSender(sendKey); err != nil {
		return nil, err
	}
	l.conn, err = net.ListenUDP("udp4", &net.UDPAddr{Port: int(port)})
	if err != nil {
		return nil, fmt.Errorf("绑定%s UDP 端口 %d 失败，请关闭其他客户端（iss、zDesk、ARD Viewer）：%w", name, port, err)
	}
	// 缓冲区设不上只影响丢包率，不是错误。
	_ = l.conn.SetReadBuffer(4 << 20)
	return l, nil
}

// audioLoop 只读并丢弃音频数据报，保持 socket 的接收缓冲不堆积。
func (s *Stream) audioLoop(l *leg) {
	buf := make([]byte, 64<<10)
	for {
		n, _, err := l.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		s.bytes.Add(uint64(n))
		s.audio.Add(1)
	}
}

// videoLoop 读视频腿，认证 RTP，拆成访问单元后投递。退出时关闭 Video channel。
func (s *Stream) videoLoop(l *leg) {
	defer s.closeVideo()
	depack := hpmedia.NewH264Depacketizer()
	waitKey := false // 溢出后丢弃一切，直到含 IDR 的访问单元
	buf := make([]byte, 64<<10)
	for {
		n, from, err := l.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		s.bytes.Add(uint64(n))
		s.datagrams.Add(1)
		if from.Addr().Unmap() != s.remote {
			s.foreign.Add(1)
			continue
		}
		data := buf[:n]
		if hpmedia.IsRTCP(data) {
			continue
		}
		h, payload, err := l.recv.RTP(data)
		if err != nil {
			s.authFail.Add(1)
			continue
		}
		if s.rtp.Add(1) == 1 {
			s.firstSSRC.Store(1<<32 | uint64(h.SSRC))
		}
		unit, lost := depack.Push(h, payload)
		if lost {
			s.lost.Add(1)
			s.RequestKeyframe()
			continue
		}
		if unit == nil {
			continue
		}
		if waitKey {
			if !hasIDR(unit) {
				continue
			}
			waitKey = false
		}
		select {
		case s.video <- unit:
			s.units.Add(1)
		default:
			// 队列满：丢这一帧就不能再送后面的 P 帧，否则花屏。
			waitKey = true
			s.RequestKeyframe()
			s.overflow.Add(1)
		}
	}
}

func (s *Stream) closeVideo() { s.videoOnce.Do(func() { close(s.video) }) }

func hasIDR(u hpmedia.AccessUnit) bool {
	for _, nal := range u {
		if len(nal) > 0 && nal[0]&0x1f == nalIDR {
			return true
		}
	}
	return false
}

// sendLoop 每秒在两条腿上发接收者报告；视频腿在首个 RTP 认证前，或被要求关键帧时，最多每 500 ms 发 PLI。
func (s *Stream) sendLoop(audio, video *leg) {
	report := time.NewTicker(time.Second)
	pli := time.NewTicker(500 * time.Millisecond)
	defer report.Stop()
	defer pli.Stop()
	emit := func(l *leg, packet []byte) {
		if p, err := l.send.RTCP(packet); err == nil {
			_, _ = l.conn.WriteToUDPAddrPort(p, l.dest)
		}
	}
	sendRR := func() {
		emit(audio, hpmedia.ReceiverReport(audio.ssrc))
		emit(video, hpmedia.ReceiverReport(video.ssrc))
	}
	sendRR()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-report.C:
			sendRR()
		case <-pli.C:
			if s.rtp.Load() == 0 || s.wantKey.Swap(false) {
				emit(video, hpmedia.PLI(video.ssrc, uint32(s.firstSSRC.Load())))
			}
		}
	}
}

// Close 停止所有 goroutine、关闭 socket 并等它们退出；可重复调用。返回后端口可立即重新绑定。
func (s *Stream) Close() error {
	s.mu.Lock()
	s.closed = true
	legs := s.legs
	s.mu.Unlock()
	s.cancel()
	for _, l := range legs {
		_ = l.conn.Close()
	}
	s.wg.Wait()
	if len(legs) == 0 {
		// 没启动过视频 goroutine，由这里关闭 channel（只会有一次：legs 为空且 closed 之后不会再启动）。
		s.closeVideo()
	}
	return nil
}
