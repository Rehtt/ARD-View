// Package hpstream 是高性能模式会话的媒体部分：协商状态机、两条 UDP 腿、
// RTCP 保活和视频拆包。流程与 tools/ardprobe 在真机上验证过的一致。
//
// 本包不依赖 mygo，不打印也不记录密钥、0x1c 消息或码流内容。
package hpstream

import (
	"context"
	"crypto/rand"
	"fmt"

	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rehtt/ard-view/internal/hpmedia"
	"github.com/Rehtt/ard-view/internal/session"
)

// videoQueue 是视频访问单元队列的容量。
const videoQueue = 8

// audioQueue 是音频单元队列的容量。
const audioQueue = 32

// audioPT 是 Mac 音频 RTP 的负载类型（裸 AAC-ELD 访问单元）。
const audioPT = 101

// AudioUnit 是一个音频 RTP 包的负载（AAC-ELD 访问单元）。Data 是拷贝，调用方可持有。
type AudioUnit struct {
	Seq  uint16
	SSRC uint32
	Data []byte
}

// nalIDR 是 H.264 IDR 切片的 NAL 类型。
const nalIDR = 5

// HEVC IRAP 切片可用于关键帧恢复。
const (
	hevcIRAPFirst = 16
	hevcIRAPLast  = 23
)

// Stats 是只读计数。
type Stats struct {
	Stage          string // 协商进度：等待布局、等待端口、已发 offer、已应答
	Codec          string // 会话选择的视频编码：H.264 或 HEVC
	Offered        bool   // offer 已成功发出
	Datagrams      uint64 // 视频腿收到的数据报数（过滤来源地址之前）
	Foreign        uint64 // 视频腿来自其他地址的数据报数
	AuthFail       uint64 // 视频腿 RTP 认证失败数（含过旧）
	Units          uint64 // 成功投递进 Video channel 的访问单元数
	AudioDatagrams uint64 // 音频腿数据报数
	AudioRTP       uint64 // 音频腿认证成功的 RTP 包数
	AudioUnits     uint64 // 成功投递进 Audio channel 的单元数
	AudioOverflow  uint64 // Audio 队列满、丢掉最旧单元的次数
	AudioAuthFail  uint64 // 音频腿 RTP 认证失败数（含过旧）
	RTP            uint64 // 视频腿认证成功的 RTP 包数
	Lost           uint64 // 拆包器报告的丢包次数
	Overflow       uint64 // 队列溢出次数
	Bytes          uint64 // 两条腿累计收到的 UDP 字节数
	KeyReqs        uint64 // RequestKeyframe 的调用次数
	Offers         uint64 // 已发 0x1c 的次数（含初始 offer）
	Answers        uint64 // 收到 Mac 应答的次数
	Resizes        uint64 // 已发 0x1d 的次数
	LayoutW        int    // 最近一次布局的像素宽
	LayoutH        int    // 最近一次布局的像素高
}

// Config 是 New 的参数。
type Config struct {
	Remote      netip.Addr
	SendMedia   func([]byte) error // 发 0x1c
	SendDisplay func([]byte) error // 发 0x1d；为 nil 时不降分辨率
	HEVC        bool               // 为真时选用 HEVC；零值使用 H.264
	// 首个应答后请求的显示尺寸（像素，1x）；0 表示不请求。
	ResizeWidth, ResizeHeight int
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
	name    string
	conn    *sharedPort
	port    uint16
	remote  netip.Addr
	receive func([]byte) bool
	count   func(size int, foreign, invalid bool)
	recv    *hpmedia.Receiver // 两条腿都认证 RTP
	send    *hpmedia.Sender
	ssrc    uint32
	dest    netip.AddrPort
}

// Stream 是一次高性能会话的媒体部分。
type Stream struct {
	remote netip.Addr
	cfg    Config
	send   func([]byte) error
	offers *hpmedia.Offers

	// 测试用：改写 RR/PLI 的目的地址（回环测试里对端端口就是本机端口）。
	dest func(port uint16) netip.AddrPort

	// 协商状态，只在 Feed 里访问（RFB 读 goroutine）。
	pixelW, pixelH        int
	haveLayout, havePorts bool
	audioPort, videoPort  uint16
	offered               bool
	offeredW, offeredH    int // 最近一次 0x1c 用的像素尺寸

	// 动态 0x1d 的状态，Resize（任意 goroutine）和 onAnswer（读 goroutine）共用，由 resizeMu 保护。
	resizeMu  sync.Mutex
	want      [2]int // 最近请求的目标尺寸
	requested [2]int // 最近一次实际发出的 0x1d 尺寸
	answered  bool   // 已收到第一个应答

	mu     sync.Mutex // 保护 closed 和 legs
	closed bool
	legs   []*leg

	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	video     chan hpmedia.AccessUnit
	videoOnce sync.Once
	audioCh   chan AudioUnit
	audioOnce sync.Once

	wantKey                             atomic.Bool
	lastSSRC                            atomic.Uint64 // 最近一个认证通过的视频 RTP 的 SSRC；高位为 1 表示已知
	offerCount, answerCount             atomic.Uint64
	resizes                             atomic.Uint64
	layoutW, layoutH                    atomic.Int64
	rtp, lost, overflow, bytes, keyReqs atomic.Uint64

	stage                                      atomic.Int32
	offerSent                                  atomic.Bool
	datagrams, foreign, authFail, units, audio atomic.Uint64
	audioRTP, audioAuthFail                    atomic.Uint64
	audioUnits, audioOverflow                  atomic.Uint64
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

// New 生成 offer 的密钥和 SSRC。cfg.Remote 是 Mac 的 IPv4 地址。不绑定端口。
func New(cfg Config) (*Stream, error) {
	codec := hpmedia.H264
	if cfg.HEVC {
		codec = hpmedia.HEVC
	}
	offers, err := hpmedia.NewOffers(codec, 1, rand.Reader)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Stream{
		remote: cfg.Remote.Unmap(), cfg: cfg, send: cfg.SendMedia, offers: offers,
		ctx: ctx, cancel: cancel, video: make(chan hpmedia.AccessUnit, videoQueue),
		audioCh: make(chan AudioUnit, audioQueue),
	}, nil
}

// Video 返回完整访问单元的有界 channel。Close 后、视频接收 goroutine 退出后关闭。
func (s *Stream) Video() <-chan hpmedia.AccessUnit { return s.video }

// Audio 返回音频单元的有界 channel（只含 PT 101）。队列满时丢最旧的一个再放新的（延迟优先），
// 计入 AudioOverflow。Close 后、音频接收 goroutine 退出后关闭；没启动过时由 Close 关闭。
func (s *Stream) Audio() <-chan AudioUnit { return s.audioCh }

// RequestKeyframe 让发送 goroutine 尽快发 PLI（合并，最多每 500 ms 一次）。可从任意 goroutine 调用。
func (s *Stream) RequestKeyframe() {
	s.keyReqs.Add(1)
	s.wantKey.Store(true)
}

// Stats 返回当前计数。
func (s *Stream) Stats() Stats {
	codec := "H.264"
	if s.cfg.HEVC {
		codec = "HEVC"
	}
	return Stats{
		Stage: stageNames[s.stage.Load()], Codec: codec, Offered: s.offerSent.Load(),
		Datagrams: s.datagrams.Load(), Foreign: s.foreign.Load(), AuthFail: s.authFail.Load(),
		Units: s.units.Load(), AudioDatagrams: s.audio.Load(),
		AudioRTP: s.audioRTP.Load(), AudioUnits: s.audioUnits.Load(), AudioOverflow: s.audioOverflow.Load(), AudioAuthFail: s.audioAuthFail.Load(),
		RTP: s.rtp.Load(), Lost: s.lost.Load(), Overflow: s.overflow.Load(), Bytes: s.bytes.Load(), KeyReqs: s.keyReqs.Load(),
		Offers: s.offerCount.Load(), Answers: s.answerCount.Load(), Resizes: s.resizes.Load(),
		LayoutW: int(s.layoutW.Load()), LayoutH: int(s.layoutH.Load()),
	}
}

// Feed 处理一条服务端更新（只在 RFB 读 goroutine 里调用）。布局和端口到齐时：绑定两条腿、
// 启动接收和发送 goroutine、发送 offer，只做一次。之后：
//   - 第一个应答到达且目标尺寸（Resize 记下的，或配置的兜底）与 offer 尺寸不同时，发一次动态 0x1d；
//   - 布局的像素尺寸与最近一次 0x1c 不同时，用同一个 Offers（同样的密钥和 SSRC）按布局尺寸再发 0x1c，
//     Mac 在布局之后停止发媒体，直到收到新的 0x1c。尺寸相同的布局不触发，所以不会循环。
//
// 不重新绑定端口，两条腿和发送 goroutine 一直运行。Mac 回 message 3 时返回错误。
func (s *Stream) Feed(u session.Update) error {
	var newW, newH int
	if l := u.Layout; l != nil && l.PixelWidth > 0 && l.PixelHeight > 0 {
		s.pixelW, s.pixelH, s.haveLayout = l.PixelWidth, l.PixelHeight, true
		s.layoutW.Store(int64(l.PixelWidth))
		s.layoutH.Store(int64(l.PixelHeight))
		newW, newH = l.PixelWidth, l.PixelHeight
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
				s.answerCount.Add(1)
				s.advance(stageAnswered)
				if err := s.onAnswer(s.offeredW, s.offeredH); err != nil {
					return err
				}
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
	if s.offered {
		if newW > 0 && (newW != s.offeredW || newH != s.offeredH) {
			return s.reoffer(newW, newH)
		}
		return nil
	}
	if !s.haveLayout || !s.havePorts {
		return nil
	}
	s.offered = true
	return s.start()
}

// onAnswer 在第一个应答时记下 answered，并发出第一次 0x1d：优先用 Resize 记下的 want，
// 没有则用 cfg 的兜底尺寸；与 offer 尺寸相同或为 0 则不发。offerW/H 由调用方（读 goroutine）传入。
func (s *Stream) onAnswer(offerW, offerH int) error {
	s.resizeMu.Lock()
	defer s.resizeMu.Unlock()
	if s.answered {
		return nil
	}
	s.answered = true
	w, h := s.want[0], s.want[1]
	if w <= 0 || h <= 0 {
		w, h = s.cfg.ResizeWidth, s.cfg.ResizeHeight
	}
	if w <= 0 || h <= 0 || (w == offerW && h == offerH) {
		return nil
	}
	return s.sendResizeLocked(w, h)
}

// Resize 请求 Mac 把输出改成 w×h（像素，1x）。可从任意 goroutine 调用。
// 还没收到第一个应答时只记录，应答时再发；去重按上次请求的尺寸（Mac 可能回更小的布局）。
func (s *Stream) Resize(w, h int) error {
	if w <= 0 || h <= 0 || s.cfg.SendDisplay == nil {
		return nil
	}
	s.resizeMu.Lock()
	defer s.resizeMu.Unlock()
	s.want = [2]int{w, h}
	if !s.answered || s.want == s.requested {
		return nil
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil
	}
	return s.sendResizeLocked(w, h)
}

// sendResizeLocked 发 0x1d；调用方持有 resizeMu。
func (s *Stream) sendResizeLocked(w, h int) error {
	if s.cfg.SendDisplay == nil {
		return nil
	}
	msg := hpmedia.DisplayConfiguration(uint16(w), uint16(h), uint16(w), uint16(h), true)
	if err := s.cfg.SendDisplay(msg); err != nil {
		return fmt.Errorf("发送显示配置：%w", err)
	}
	s.requested = [2]int{w, h}
	s.resizes.Add(1)
	return nil
}

// reoffer 用同一个 Offers 按新尺寸再发一次 0x1c（密钥和 SSRC 不变，端口和两条腿不变）。
func (s *Stream) reoffer(w, h int) error {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return nil
	}
	msg, err := s.offers.Configuration(uint16(w), uint16(h))
	if err != nil {
		return err
	}
	if err := s.send(msg); err != nil {
		return fmt.Errorf("重新发送 offer：%w", err)
	}
	s.offeredW, s.offeredH = w, h
	s.offerCount.Add(1)
	return nil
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
		audio.unsubscribe()
		s.mu.Unlock()
		return err
	}
	msg, err := s.offers.Configuration(uint16(s.pixelW), uint16(s.pixelH))
	if err != nil {
		audio.unsubscribe()
		video.unsubscribe()
		s.mu.Unlock()
		return err
	}
	s.legs = []*leg{audio, video}
	s.mu.Unlock()

	if err := s.send(msg); err != nil {
		return fmt.Errorf("发送 offer：%w", err)
	}
	s.offeredW, s.offeredH = s.pixelW, s.pixelH
	s.offerCount.Add(1)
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

func (s *Stream) newLeg(name string, port uint16, recvKey, sendKey [46]byte, ssrc uint32, video bool) (*leg, error) {
	l := &leg{remote: s.remote, name: name, ssrc: ssrc, dest: netip.AddrPortFrom(s.remote, port)}
	if s.dest != nil {
		l.dest = s.dest(port)
	}
	var err error
	if l.recv, err = hpmedia.NewReceiver(recvKey); err != nil {
		return nil, err
	}
	if l.send, err = hpmedia.NewSender(sendKey); err != nil {
		return nil, err
	}
	datagrams, authFail := &s.audio, &s.audioAuthFail
	if video {
		datagrams, authFail = &s.datagrams, &s.authFail
	}
	l.count = func(size int, foreign, invalid bool) {
		datagrams.Add(1)
		if foreign {
			if video {
				s.foreign.Add(1)
			}
			return
		}
		if invalid {
			authFail.Add(1)
			return
		}
		s.bytes.Add(uint64(size))
	}
	if video {
		l.receive = s.videoReceiver(l)
	} else {
		l.receive = func(data []byte) bool { return s.receiveAudio(l, data) }
	}
	if err := subscribe(port, l); err != nil {
		return nil, fmt.Errorf("绑定%s UDP 端口 %d 失败，请关闭其他客户端：%w", name, port, err)
	}
	return l, nil
}

// receiveAudio 只向本会话投递使用其密钥认证过的 AAC 负载。
func (s *Stream) receiveAudio(l *leg, data []byte) bool {
	if hpmedia.IsRTCP(data) {
		_, err := l.recv.RTCP(data)
		return err == nil
	}
	h, payload, err := l.recv.RTP(data)
	if err != nil {
		return false
	}
	s.audioRTP.Add(1)
	if h.PayloadType != audioPT || len(payload) == 0 {
		return true
	}
	u := AudioUnit{Seq: h.Sequence, SSRC: h.SSRC, Data: append([]byte(nil), payload...)}
	for {
		select {
		case s.audioCh <- u:
			s.audioUnits.Add(1)
		default:
			// 队列满：丢最旧的一个（消费者可能同时取走，也无妨），再重试。
			select {
			case <-s.audioCh:
				s.audioOverflow.Add(1)
			default:
			}
			continue
		}
		break
	}
	return true
}

// depacketizer 是两种视频拆包器共有的接口。
type depacketizer interface {
	Push(h hpmedia.RTPHeader, payload []byte) (hpmedia.AccessUnit, bool)
}

func (s *Stream) videoReceiver(l *leg) func([]byte) bool {
	var depack depacketizer
	if s.cfg.HEVC {
		depack = hpmedia.NewHEVCDepacketizer()
	} else {
		depack = hpmedia.NewH264Depacketizer()
	}
	waitKey := false
	return func(data []byte) bool {
		if hpmedia.IsRTCP(data) {
			_, err := l.recv.RTCP(data)
			return err == nil
		}
		h, payload, err := l.recv.RTP(data)
		if err != nil {
			return false
		}
		s.rtp.Add(1)
		// 记最近一个视频 SSRC：Mac 重启编码器后可能换 SSRC，PLI 要发给新的流。
		s.lastSSRC.Store(1<<32 | uint64(h.SSRC))
		unit, lost := depack.Push(h, payload)
		if lost {
			s.lost.Add(1)
			s.RequestKeyframe()
			return true
		}
		if unit == nil {
			return true
		}
		if waitKey {
			if !hasKeyframe(unit, s.cfg.HEVC) {
				return true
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
		return true
	}
}

func (s *Stream) closeAudio() { s.audioOnce.Do(func() { close(s.audioCh) }) }

func (s *Stream) closeVideo() { s.videoOnce.Do(func() { close(s.video) }) }

func hasKeyframe(u hpmedia.AccessUnit, hevc bool) bool {
	for _, nal := range u {
		if hevc {
			if len(nal) >= 2 {
				typ := (nal[0] >> 1) & 0x3f
				if typ >= hevcIRAPFirst && typ <= hevcIRAPLast {
					return true
				}
			}
		} else if len(nal) > 0 && nal[0]&0x1f == nalIDR {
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
				emit(video, hpmedia.PLI(video.ssrc, uint32(s.lastSSRC.Load())))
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
		l.unsubscribe()
	}
	s.wg.Wait()
	s.closeAudio()
	s.closeVideo()
	return nil
}
