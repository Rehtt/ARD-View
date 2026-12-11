package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rehtt/ard-view/internal/hpmedia"
	"github.com/Rehtt/ard-view/internal/session"
)

// hpFlow 是高性能协商的小状态机：布局和端口公告都到齐才发一次 offer。
type hpFlow struct {
	pixelW, pixelH   int
	haveLayout       bool
	audio, video     uint16
	havePorts        bool
	offered          bool
	answered         bool
	macPortsAnnounce int // 收到的 message 1 次数
}

// hpOffer 是该发 offer 的指令：布局像素尺寸和 Mac 公告的端口。
type hpOffer struct {
	w, h         uint16
	audio, video uint16
}

// errMacRefused 表示 Mac 回了 message 3。
type errMacRefused struct{ kind, sub uint32 }

func (e errMacRefused) Error() string {
	return fmt.Sprintf("Mac 拒绝启动媒体流（message 3，错误码 %d/%d）", e.kind, e.sub)
}

// feed 处理一条服务端更新，返回要打印的提示，以及需要发 offer 时的指令（一次会话最多一次）。
func (f *hpFlow) feed(u session.Update) (notes []string, offer *hpOffer, err error) {
	if l := u.Layout; l != nil && l.PixelWidth > 0 && l.PixelHeight > 0 {
		f.pixelW, f.pixelH, f.haveLayout = l.PixelWidth, l.PixelHeight, true
		notes = append(notes, fmt.Sprintf("布局 %d×%d 像素", l.PixelWidth, l.PixelHeight))
	}
	for _, r := range u.Media {
		switch r.Kind {
		case hpmedia.ReplyPorts:
			f.macPortsAnnounce++
			notes = append(notes, fmt.Sprintf("message 1：音频端口 %d，视频端口 %d", r.AudioPort, r.VideoPort))
			if f.offered {
				notes = append(notes, "已发过 offer，忽略这条端口公告")
				continue
			}
			f.audio, f.video, f.havePorts = r.AudioPort, r.VideoPort, true
		case hpmedia.ReplyAnswer:
			f.answered = true
			notes = append(notes, "message 2：Mac 接受了 offer")
		case hpmedia.ReplyError:
			return notes, nil, errMacRefused{r.ErrKind, r.ErrSub}
		default:
			notes = append(notes, fmt.Sprintf("未知 1010 消息类型 %d", r.Type))
		}
	}
	if !f.offered && f.haveLayout && f.havePorts {
		f.offered = true
		offer = &hpOffer{w: uint16(f.pixelW), h: uint16(f.pixelH), audio: f.audio, video: f.video}
	}
	return notes, offer, nil
}

// hpLeg 是一条媒体腿（音频或视频）：本机 UDP socket、认证用的 Receiver、发 RTCP 用的 Sender 和计数。
type hpLeg struct {
	name   string
	port   uint16
	conn   *net.UDPConn
	recv   *hpmedia.Receiver
	send   *hpmedia.Sender
	ssrc   uint32 // 本端 SSRC
	remote netip.AddrPort

	datagrams, foreign, rtpOK, forged, stale atomic.Uint64
	rtcpSR, rtcpRR, rtcpOther, rtcpBad       atomic.Uint64
	// 第一个认证成功的 RTP 包：PT、SSRC、耗时，仅接收 goroutine 写，goroutine 退出后读。
	// firstSSRC 高位为 1 表示已知，供发送 goroutine 读。
	firstPT      uint8
	firstSSRC    atomic.Uint64
	firstElapsed time.Duration
	// 视频腿的 PLI 请求：丢包后由接收 goroutine 置位，发送 goroutine 取走。
	wantKey atomic.Bool
}

func newLeg(name string, port uint16, remoteIP netip.Addr, recvKey, sendKey [46]byte, ssrc uint32) (*hpLeg, error) {
	recv, err := hpmedia.NewReceiver(recvKey)
	if err != nil {
		return nil, err
	}
	snd, err := hpmedia.NewSender(sendKey)
	if err != nil {
		return nil, err
	}
	c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: int(port)})
	if err != nil {
		return nil, fmt.Errorf("绑定 %s UDP 端口 %d 失败，请关闭其他客户端（iss、zDesk、ARD Viewer）：%w", name, port, err)
	}
	// 缓冲区设不上只影响丢包率，不是错误。
	_ = c.SetReadBuffer(4 << 20)
	return &hpLeg{name: name, port: port, conn: c, recv: recv, send: snd, ssrc: ssrc,
		remote: netip.AddrPortFrom(remoteIP, port)}, nil
}

// receive 读 UDP 直到 socket 关闭。video 腿用 onRTP 回调通知认证成功的 RTP 包。
func (l *hpLeg) receive(offerAt *atomic.Int64, onRTP func(total uint64), onPacket func(hpmedia.RTPHeader, []byte)) {
	buf := make([]byte, 64<<10)
	for {
		n, from, err := l.conn.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		l.datagrams.Add(1)
		if from.Addr().Unmap() != l.remote.Addr() {
			l.foreign.Add(1)
			continue
		}
		data := buf[:n]
		if hpmedia.IsRTCP(data) {
			typ, err := l.recv.RTCP(data)
			switch {
			case err != nil:
				l.rtcpBad.Add(1)
			case typ == 200:
				l.rtcpSR.Add(1)
			case typ == 201:
				l.rtcpRR.Add(1)
			default:
				l.rtcpOther.Add(1)
			}
			continue
		}
		h, payload, err := l.recv.RTP(data)
		switch {
		case errors.Is(err, hpmedia.ErrStale):
			l.stale.Add(1)
		case err != nil:
			l.forged.Add(1)
		default:
			total := l.rtpOK.Add(1)
			if total == 1 {
				l.firstPT = h.PayloadType
				if at := offerAt.Load(); at != 0 {
					l.firstElapsed = time.Since(time.Unix(0, at))
				}
				l.firstSSRC.Store(1<<32 | uint64(h.SSRC))
			}
			if onRTP != nil {
				onRTP(total)
			}
			if onPacket != nil {
				onPacket(h, payload)
			}
		}
	}
}

// sendLoop 从发出 offer 起每秒发一个接收者报告；视频腿在首个 RTP 认证前，或被要求关键帧时，最多每 500 ms 发 PLI。
func sendLoop(ctx context.Context, legs []*hpLeg, video *hpLeg) {
	report := time.NewTicker(time.Second)
	pli := time.NewTicker(500 * time.Millisecond)
	defer report.Stop()
	defer pli.Stop()
	emit := func(l *hpLeg, packet []byte) {
		if p, err := l.send.RTCP(packet); err == nil {
			_, _ = l.conn.WriteToUDPAddrPort(p, l.remote)
		}
	}
	send := func() {
		for _, l := range legs {
			emit(l, hpmedia.ReceiverReport(l.ssrc))
		}
	}
	send()
	for {
		select {
		case <-ctx.Done():
			return
		case <-report.C:
			send()
		case <-pli.C:
			if video.rtpOK.Load() == 0 || video.wantKey.Swap(false) {
				var media uint32
				if v := video.firstSSRC.Load(); v != 0 {
					media = uint32(v)
				}
				emit(video, hpmedia.PLI(video.ssrc, media))
			}
		}
	}
}

// hpIO 把会话换成函数，便于不用真连接测试。
type hpIO struct {
	read       func() (session.Update, error)
	sendConfig func([]byte) error
	interrupt  func() // 让阻塞中的 read 返回
}

type hpOptions struct {
	codec    hpmedia.Codec
	wait     time.Duration
	remoteIP netip.Addr
	passRTP  uint64 // 视频 RTP 认证成功多少个就提前结束；开了 dumpPath 时不用
	dumpPath string // 非空时把 H.264 码流写成 Annex B 文件（只支持 h264）
	dumpMax  int    // 写满多少帧提前结束
	// 非空时把音频 RTP 的解密负载写入文件（u16 大端长度 + 负载），并打印格式统计；含系统声音。
	audioDumpPath string
	audioMax      int       // 写满多少个单元提前结束
	rand          io.Reader // 测试用：为 nil 时用 crypto/rand
}

// lockedWriter 让多个 goroutine 安全共用一个输出。
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// hpVerdict 按计数判断结果；ok 为真表示通过，否则 reason 说明哪一环没到。
func hpVerdict(flow *hpFlow, videoRTPOK, videoDatagrams uint64) (ok bool, reason string) {
	switch {
	case videoRTPOK > 0:
		return true, "通过"
	case !flow.haveLayout:
		return false, "没收到显示布局"
	case !flow.havePorts:
		return false, "没收到 message 1（端口公告）"
	case !flow.answered:
		return false, "没收到应答（message 2）"
	case videoDatagrams == 0:
		return false, "一个 UDP 包都没收到"
	default:
		return false, "收到 UDP 但全部认证失败"
	}
}

// runHP 完成一次高性能协商探测，总时长不超过 opts.wait。
func runHP(io_ hpIO, opts hpOptions, out io.Writer) (err error) {
	out = &lockedWriter{w: out}
	rnd := opts.rand
	if rnd == nil {
		rnd = rand.Reader
	}
	offers, err := hpmedia.NewOffers(opts.codec, 1, rnd)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), opts.wait)
	defer cancel()
	var offerAt atomic.Int64
	var dump *h264Dump
	var adump *audioDump
	// 所有开着的 dump 都满了才结束；只开音频时视频不再用 passRTP 提前结束。
	var pending atomic.Int32
	finish := func() {
		if pending.Add(-1) <= 0 {
			cancel()
		}
	}
	if opts.dumpPath != "" {
		if opts.codec != hpmedia.H264 {
			return errors.New("-hp-dump 只支持 h264")
		}
		f, createErr := os.Create(opts.dumpPath)
		if createErr != nil {
			return fmt.Errorf("创建 %s：%w", opts.dumpPath, createErr)
		}
		defer func() {
			if cerr := f.Close(); cerr != nil && err == nil {
				err = fmt.Errorf("关闭 %s：%w", opts.dumpPath, cerr)
			}
		}()
		dump = &h264Dump{w: f, out: out, depack: hpmedia.NewH264Depacketizer(), limit: opts.dumpMax,
			offerAt: &offerAt, wantKey: new(atomic.Bool), done: finish}
		pending.Add(1)
	}
	if opts.audioDumpPath != "" {
		f, createErr := os.Create(opts.audioDumpPath)
		if createErr != nil {
			return fmt.Errorf("创建 %s：%w", opts.audioDumpPath, createErr)
		}
		defer func() {
			if cerr := f.Close(); cerr != nil && err == nil {
				err = fmt.Errorf("关闭 %s：%w", opts.audioDumpPath, cerr)
			}
		}()
		adump = &audioDump{w: f, limit: opts.audioMax, done: finish}
		pending.Add(1)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-ctx.Done()
		io_.interrupt()
	}()

	flow := &hpFlow{}
	var legs []*hpLeg
	var audio, video *hpLeg
	var loopErr error
	for ctx.Err() == nil {
		u, err := io_.read()
		if err != nil {
			if ctx.Err() == nil {
				loopErr = fmt.Errorf("读取会话：%w", err)
			}
			break
		}
		notes, offer, err := flow.feed(u)
		for _, n := range notes {
			_, _ = fmt.Fprintln(out, n)
		}
		if err != nil {
			loopErr = err
			break
		}
		if offer == nil {
			continue
		}
		// 先绑定端口，再发 offer：Mac 收到 offer 后立刻开始发包。
		if audio, err = newLeg("音频", offer.audio, opts.remoteIP, offers.AudioKeys().ServerToViewer, offers.AudioKeys().ViewerToServer, offers.AudioSSRC()); err != nil {
			loopErr = err
			break
		}
		legs = append(legs, audio)
		if video, err = newLeg("视频", offer.video, opts.remoteIP, offers.VideoKeys().ServerToViewer, offers.VideoKeys().ViewerToServer, offers.VideoSSRC()); err != nil {
			loopErr = err
			break
		}
		legs = append(legs, video)
		msg, err := offers.Configuration(offer.w, offer.h)
		if err != nil {
			loopErr = err
			break
		}
		for _, l := range legs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var onRTP func(uint64)
				var onPacket func(hpmedia.RTPHeader, []byte)
				if l == video && dump != nil {
					dump.wantKey = &l.wantKey
					onPacket = dump.packet
				} else if l == audio && adump != nil {
					onPacket = adump.packet
				} else if l == video && adump == nil {
					onRTP = func(total uint64) {
						if total >= opts.passRTP {
							cancel()
						}
					}
				}
				l.receive(&offerAt, onRTP, onPacket)
			}()
		}
		offerAt.Store(time.Now().UnixNano())
		if err := io_.sendConfig(msg); err != nil {
			loopErr = fmt.Errorf("发送 offer：%w", err)
			break
		}
		_, _ = fmt.Fprintf(out, "已发 offer（%d×%d），本机监听 UDP 音频 %d、视频 %d\n", offer.w, offer.h, offer.audio, offer.video)
		wg.Add(1)
		go func() { defer wg.Done(); sendLoop(ctx, legs, video) }()
	}

	// 收尾：通知所有 goroutine 退出，关 socket 后等待。
	cancel()
	for _, l := range legs {
		_ = l.conn.Close()
	}
	wg.Wait()
	if loopErr != nil {
		return loopErr
	}
	var rtpOK, datagrams uint64
	if video != nil {
		rtpOK, datagrams = video.rtpOK.Load(), video.datagrams.Load()
	}
	for _, l := range legs {
		_, _ = fmt.Fprintf(out, "汇总 %s：数据报 %d，他处来包 %d，RTP 认证成功 %d，认证失败 %d，过旧 %d，RTCP SR %d RR %d 其他 %d 认证失败 %d\n",
			l.name, l.datagrams.Load(), l.foreign.Load(), l.rtpOK.Load(), l.forged.Load(), l.stale.Load(),
			l.rtcpSR.Load(), l.rtcpRR.Load(), l.rtcpOther.Load(), l.rtcpBad.Load())
	}
	if video != nil && rtpOK > 0 {
		_, _ = fmt.Fprintf(out, "首个视频 RTP：PT %d，SSRC %08x，距 offer %v\n",
			video.firstPT, uint32(video.firstSSRC.Load()), video.firstElapsed.Round(time.Millisecond))
	}
	if dump != nil {
		_, _ = fmt.Fprintf(out, "H.264：完整帧 %d，丢包 %d，写入 %d 字节 到 %s\n", dump.frames, dump.lost, dump.written, opts.dumpPath)
		if dump.writeErr != nil {
			return fmt.Errorf("写 %s：%w", opts.dumpPath, dump.writeErr)
		}
	}
	if adump != nil {
		adump.stats.report(out)
		_, _ = fmt.Fprintf(out, "音频：写入 %d 字节 到 %s\n", adump.written, opts.audioDumpPath)
		if adump.writeErr != nil {
			return fmt.Errorf("写 %s：%w", opts.audioDumpPath, adump.writeErr)
		}
	}
	ok, reason := hpVerdict(flow, rtpOK, datagrams)
	if ok && dump != nil && dump.frames == 0 {
		ok, reason = false, "有视频包但没拼出完整帧"
	}
	if ok && adump != nil && adump.stats.units == 0 {
		ok, reason = false, "没收到音频 RTP"
	}
	if !ok {
		return errors.New(reason)
	}
	_, err = fmt.Fprintln(out, reason)
	return err
}

// hpRemoteIP 取 TCP 连接对端的 IPv4 地址；媒体流只在 IPv4 上监听。
func hpRemoteIP(conn net.Conn) (netip.Addr, error) {
	tcp, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok {
		return netip.Addr{}, errors.New("连接不是 TCP")
	}
	ip, ok := netip.AddrFromSlice(tcp.IP)
	if !ok || !ip.Unmap().Is4() {
		return netip.Addr{}, fmt.Errorf("高性能探测只支持 IPv4 对端，得到 %v", tcp.IP)
	}
	return ip.Unmap(), nil
}
