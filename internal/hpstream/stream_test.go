package hpstream

import (
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/srtp/v3"
	"github.com/rehtt/ard/internal/hpmedia"
	"github.com/rehtt/ard/internal/session"
)

func freeUDPPort(t *testing.T) uint16 {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	return uint16(c.LocalAddr().(*net.UDPAddr).Port)
}

func layoutUpdate(w, h int) session.Update {
	return session.Update{Layout: &session.Layout{PixelWidth: w, PixelHeight: h}}
}

func portsUpdate(audio, video uint16) session.Update {
	return session.Update{Media: []hpmedia.Reply{{Kind: hpmedia.ReplyPorts, AudioPort: audio, VideoPort: video}}}
}

// fakeMac 模拟 Mac：用 offer 里的 Mac→查看端密钥加密 RTP，收 RR/PLI 的 socket 也在这里。
type fakeMac struct {
	t     *testing.T
	conn  *net.UDPConn // 收查看端发来的 RTCP
	enc   *srtp.Context
	out   *net.UDPConn // 发 RTP 的 socket，源地址 127.0.0.1
	to    *net.UDPAddr
	ssrc  uint32
	seq   uint16
	ts    uint32
	audio uint16
	video uint16
}

type harness struct {
	s    *Stream
	mac  *fakeMac
	sent atomic.Int32
	wire *hpmedia.Receiver // 解 Mac 端收到的查看端 RTCP（视频腿密钥）
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{}
	s, err := New(netip.MustParseAddr("127.0.0.1"), func(msg []byte) error {
		if len(msg) == 0 || msg[0] != 0x1c {
			t.Error("0x1c 消息不符")
		}
		h.sent.Add(1)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	h.s = s
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	macAddr := netip.MustParseAddrPort(conn.LocalAddr().String())
	s.dest = func(uint16) netip.AddrPort { return macAddr }
	vk := s.offers.VideoKeys()
	enc, err := srtp.CreateContext(vk.ServerToViewer[:32], vk.ServerToViewer[32:], srtp.ProtectionProfileAes256CmHmacSha1_80)
	if err != nil {
		t.Fatal(err)
	}
	out, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	h.mac = &fakeMac{t: t, conn: conn, enc: enc, out: out, ssrc: 0xcafebabe, seq: 100,
		audio: freeUDPPort(t), video: freeUDPPort(t)}
	h.mac.to = &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(h.mac.video)}
	if h.wire, err = hpmedia.NewReceiver(vk.ViewerToServer); err != nil {
		t.Fatal(err)
	}
	return h
}

// begin 送入布局和端口，触发绑定与 offer。
func (h *harness) begin() {
	h.t().Helper()
	if err := h.s.Feed(layoutUpdate(64, 48)); err != nil {
		h.t().Fatal(err)
	}
	if err := h.s.Feed(portsUpdate(h.mac.audio, h.mac.video)); err != nil {
		h.t().Fatal(err)
	}
}

func (h *harness) t() *testing.T { return h.mac.t }

// frame 发一个单 NAL 访问单元（marker 置位），idr 表示 IDR。
func (m *fakeMac) frame(idr bool, tag byte) {
	m.t.Helper()
	nal := []byte{0x41, tag}
	if idr {
		nal = []byte{0x65, tag}
	}
	m.packet(nal, m.seq)
	m.seq++
}

func (m *fakeMac) packet(payload []byte, seq uint16) {
	m.t.Helper()
	m.ts += 3000
	hdr := &rtp.Header{Version: 2, Marker: true, PayloadType: 123, SequenceNumber: seq, Timestamp: m.ts, SSRC: m.ssrc}
	raw, err := hdr.Marshal()
	if err != nil {
		m.t.Fatal(err)
	}
	pkt, err := m.enc.EncryptRTP(nil, append(raw, payload...), nil)
	if err != nil {
		m.t.Fatal(err)
	}
	if _, err := m.out.WriteToUDP(pkt, m.to); err != nil {
		m.t.Fatal(err)
	}
}

func recvUnit(t *testing.T, s *Stream) hpmedia.AccessUnit {
	t.Helper()
	select {
	case u, ok := <-s.Video():
		if !ok {
			t.Fatal("Video 已关闭")
		}
		return u
	case <-time.After(3 * time.Second):
		t.Fatal("等访问单元超时")
	}
	return nil
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for i := 0; i < 600; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

func TestLoopbackVideoAndRTCP(t *testing.T) {
	h := newHarness(t)
	h.begin()
	if h.sent.Load() != 1 {
		t.Fatalf("offer 发送次数 %d", h.sent.Load())
	}
	h.mac.frame(true, 7)
	u := recvUnit(t, h.s)
	if len(u) != 1 || len(u[0]) != 2 || u[0][0] != 0x65 || u[0][1] != 7 {
		t.Fatalf("访问单元不符：%x", u)
	}
	// Mac 端应收到 RR（每秒）；首个 RTP 前和请求关键帧时还有 PLI。读到至少一个数据报并认证成功。
	_ = h.mac.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 2048)
	n, _, err := h.mac.conn.ReadFromUDP(buf)
	if err != nil {
		t.Fatal(err)
	}
	if !hpmedia.IsRTCP(buf[:n]) {
		t.Fatal("Mac 端收到的不是 RTCP")
	}
	if _, err := h.wire.RTCP(buf[:n]); err != nil {
		// 音频腿的 RR 用音频密钥，认证不过属正常；只要求视频腿的报文能被解出，下面继续读。
		_ = err
	}
	h.s.RequestKeyframe()
	gotPLI := false
	for i := 0; i < 20 && !gotPLI; i++ {
		n, _, err := h.mac.conn.ReadFromUDP(buf)
		if err != nil {
			t.Fatal(err)
		}
		if typ, err := h.wire.RTCP(buf[:n]); err == nil && typ == 206 {
			gotPLI = true
		}
	}
	if !gotPLI {
		t.Fatal("没收到视频腿的 PLI")
	}
	if st := h.s.Stats(); st.RTP != 1 || st.Bytes == 0 {
		t.Fatalf("计数不符：%+v", st)
	}
}

func TestOverflowWaitsForIDR(t *testing.T) {
	h := newHarness(t)
	h.begin()
	// 先塞满队列（容量 8）。
	for i := 0; i < videoQueue; i++ {
		h.mac.frame(i == 0, byte(i))
	}
	waitFor(t, "队列填满", func() bool { return len(h.s.video) == videoQueue })
	before := h.s.Stats().KeyReqs
	h.mac.frame(false, 100) // 溢出，丢弃
	waitFor(t, "溢出计数", func() bool { return h.s.Stats().Overflow == 1 })
	if h.s.Stats().KeyReqs <= before {
		t.Fatal("溢出时应请求关键帧")
	}
	// 消费端读空。
	for i := 0; i < videoQueue; i++ {
		recvUnit(t, h.s)
	}
	// 之后的 P 帧不投递。
	h.mac.frame(false, 101)
	h.mac.frame(false, 102)
	waitFor(t, "P 帧被收下", func() bool { return h.s.Stats().RTP == uint64(videoQueue+3) })
	select {
	case u := <-h.s.Video():
		t.Fatalf("等待关键帧期间不应投递：%x", u)
	case <-time.After(100 * time.Millisecond):
	}
	// IDR 到来后恢复。
	h.mac.frame(true, 103)
	u := recvUnit(t, h.s)
	if u[0][0] != 0x65 || u[0][1] != 103 {
		t.Fatalf("应收到 IDR：%x", u)
	}
	h.mac.frame(false, 104)
	if u := recvUnit(t, h.s); u[0][1] != 104 {
		t.Fatalf("恢复后的 P 帧不符：%x", u)
	}
}

func TestCloseReleasesPortsAndChannel(t *testing.T) {
	h := newHarness(t)
	h.begin()
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.s.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case _, ok := <-h.s.Video():
		if ok {
			t.Fatal("Close 后不应再有数据")
		}
	case <-time.After(time.Second):
		t.Fatal("Close 后 Video 应已关闭")
	}
	for _, port := range []uint16{h.mac.audio, h.mac.video} {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: int(port)})
		if err != nil {
			t.Fatalf("端口 %d 应可立即重绑：%v", port, err)
		}
		_ = c.Close()
	}
}

func TestFeedAfterCloseStartsNothing(t *testing.T) {
	h := newHarness(t)
	_ = h.s.Close()
	h.begin()
	if h.sent.Load() != 0 || len(h.s.legs) != 0 {
		t.Fatal("Close 之后 Feed 不应绑定端口或发 offer")
	}
	if _, ok := <-h.s.Video(); ok {
		t.Fatal("Video 应已关闭")
	}
}

func TestCloseWithoutFeed(t *testing.T) {
	s, err := New(netip.MustParseAddr("127.0.0.1"), func([]byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if _, ok := <-s.Video(); ok {
		t.Fatal("Video 应已关闭")
	}
}

func TestRefusedAndOfferOnce(t *testing.T) {
	h := newHarness(t)
	h.begin()
	// 第二条端口公告和新布局都不应再发 offer，也不应重新绑定。
	if err := h.s.Feed(portsUpdate(1, 2)); err != nil {
		t.Fatal(err)
	}
	if err := h.s.Feed(layoutUpdate(10, 10)); err != nil {
		t.Fatal(err)
	}
	if h.sent.Load() != 1 {
		t.Fatalf("offer 发送次数 %d", h.sent.Load())
	}
	err := h.s.Feed(session.Update{Media: []hpmedia.Reply{{Kind: hpmedia.ReplyError, ErrKind: 1, ErrSub: 2}}})
	var refused ErrMacRefused
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "1/2") {
		t.Fatalf("message 3 应返回错误：%v", err)
	}
}

func TestPortInUse(t *testing.T) {
	h := newHarness(t)
	busy, err := net.ListenUDP("udp4", &net.UDPAddr{Port: int(h.mac.audio)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	_ = h.s.Feed(layoutUpdate(64, 48))
	err = h.s.Feed(portsUpdate(h.mac.audio, h.mac.video))
	if err == nil || !strings.Contains(err.Error(), "关闭其他客户端") {
		t.Fatalf("应提示端口被占用：%v", err)
	}
	if h.sent.Load() != 0 {
		t.Fatal("绑定失败不应发 offer")
	}
}

func TestSendFailureReturned(t *testing.T) {
	s, _ := New(netip.MustParseAddr("127.0.0.1"), func([]byte) error { return errors.New("boom") })
	defer func() { _ = s.Close() }()
	err := func() error {
		if err := s.Feed(layoutUpdate(64, 48)); err != nil {
			return err
		}
		return s.Feed(portsUpdate(freeUDPPort(t), freeUDPPort(t)))
	}()
	if err == nil || !strings.Contains(err.Error(), "发送 offer") {
		t.Fatalf("应返回发送错误：%v", err)
	}
}

func TestDiagnosticCounters(t *testing.T) {
	h := newHarness(t)
	if st := h.s.Stats(); st.Stage != "等待布局" || st.Offered {
		t.Fatalf("初始状态不符：%+v", st)
	}
	if err := h.s.Feed(layoutUpdate(64, 48)); err != nil {
		t.Fatal(err)
	}
	if st := h.s.Stats(); st.Stage != "等待端口" {
		t.Fatalf("布局后阶段 %q", st.Stage)
	}
	if err := h.s.Feed(portsUpdate(h.mac.audio, h.mac.video)); err != nil {
		t.Fatal(err)
	}
	if st := h.s.Stats(); st.Stage != "已发 offer" || !st.Offered {
		t.Fatalf("发 offer 后状态不符：%+v", st)
	}
	if err := h.s.Feed(session.Update{Media: []hpmedia.Reply{{Kind: hpmedia.ReplyAnswer}}}); err != nil {
		t.Fatal(err)
	}
	if st := h.s.Stats(); st.Stage != "已应答" {
		t.Fatalf("应答后阶段 %q", st.Stage)
	}

	// 音频腿一个数据报。
	audioAddr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(h.mac.audio)}
	if _, err := h.mac.out.WriteToUDP([]byte("x"), audioAddr); err != nil {
		t.Fatal(err)
	}
	// 视频腿：一个认证失败的数据报，一个来自其他地址的数据报，一个正常帧。
	if _, err := h.mac.out.WriteToUDP(make([]byte, 40), h.mac.to); err != nil {
		t.Fatal(err)
	}
	other, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 2)})
	if err != nil {
		t.Skipf("无法绑定 127.0.0.2：%v", err)
	}
	defer func() { _ = other.Close() }()
	if _, err := other.WriteToUDP([]byte("y"), h.mac.to); err != nil {
		t.Fatal(err)
	}
	h.mac.frame(true, 1)
	recvUnit(t, h.s)
	waitFor(t, "计数", func() bool {
		st := h.s.Stats()
		return st.AudioDatagrams == 1 && st.Datagrams == 3 && st.Foreign == 1 && st.AuthFail == 1 && st.Units == 1 && st.RTP == 1
	})
}
