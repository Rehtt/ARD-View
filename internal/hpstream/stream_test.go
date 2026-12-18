package hpstream

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rehtt/ard-view/internal/hpmedia"
	"github.com/Rehtt/ard-view/internal/session"
	"github.com/pion/rtp"
	"github.com/pion/srtp/v3"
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
	pt    uint8 // RTP 负载类型；0 表示 H.264 的 123
}

type harness struct {
	s    *Stream
	mac  *fakeMac
	sent atomic.Int32

	mu       sync.Mutex
	offers   [][]byte          // 已发的 0x1c
	displays [][]byte          // 已发的 0x1d
	wire     *hpmedia.Receiver // 解 Mac 端收到的查看端 RTCP（视频腿密钥）
}

func newHarness(t *testing.T, resize ...[2]int) *harness {
	t.Helper()
	return newHarnessCodec(t, false, resize...)
}

// newHarnessCodec 同 newHarness，hevc 为真时会话选用 HEVC，Mac 端发包用 PT 100。
func newHarnessCodec(t *testing.T, hevc bool, resize ...[2]int) *harness {
	t.Helper()
	h := &harness{}
	cfg := Config{HEVC: hevc, Remote: netip.MustParseAddr("127.0.0.1"), SendMedia: func(msg []byte) error {
		if len(msg) == 0 || msg[0] != 0x1c {
			t.Error("0x1c 消息不符")
		}
		h.sent.Add(1)
		h.mu.Lock()
		h.offers = append(h.offers, append([]byte(nil), msg...))
		h.mu.Unlock()
		return nil
	}}
	if len(resize) > 0 {
		cfg.ResizeWidth, cfg.ResizeHeight = resize[0][0], resize[0][1]
		cfg.SendDisplay = func(msg []byte) error {
			if len(msg) == 0 || msg[0] != 0x1d {
				t.Error("0x1d 消息不符")
			}
			h.mu.Lock()
			h.displays = append(h.displays, append([]byte(nil), msg...))
			h.mu.Unlock()
			return nil
		}
	}
	s, err := New(cfg)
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
	if hevc {
		h.mac.pt = 100
	}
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
	pt := m.pt
	if pt == 0 {
		pt = 123
	}
	hdr := &rtp.Header{Version: 2, Marker: true, PayloadType: pt, SequenceNumber: seq, Timestamp: m.ts, SSRC: m.ssrc}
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

// offerMentionsHEVC 解出 0x1c 里 zlib 压缩的媒体 blob，看有没有 HEVC 编码项（特征串 POSE:4 只出现在 HEVC 项里）。
func offerMentionsHEVC(t *testing.T, msg []byte) bool {
	t.Helper()
	for i := 0; i+1 < len(msg); i++ {
		if msg[i] != 0x78 {
			continue
		}
		zr, err := zlib.NewReader(bytes.NewReader(msg[i:]))
		if err != nil {
			continue
		}
		blob, err := io.ReadAll(zr)
		if err == nil && bytes.Contains(blob, []byte("FLS;")) {
			return bytes.Contains(blob, []byte("POSE:4"))
		}
	}
	t.Fatal("0x1c 里没找到媒体 blob")
	return false
}

func TestOfferCodec(t *testing.T) {
	for _, hevc := range []bool{false, true} {
		h := newHarnessCodec(t, hevc)
		h.begin()
		h.mu.Lock()
		msg := h.offers[0]
		h.mu.Unlock()
		if got := offerMentionsHEVC(t, msg); got != hevc {
			t.Errorf("hevc=%v：offer 含 PT 100 为 %v", hevc, got)
		}
		want := "H.264"
		if hevc {
			want = "HEVC"
		}
		if c := h.s.Stats().Codec; c != want {
			t.Errorf("hevc=%v：Stats.Codec = %q", hevc, c)
		}
	}
}

// HEVC 会话：PT 100 的单 NAL 包和分片包都能交出访问单元，等待关键帧时只认 IRAP。
func TestHEVCVideo(t *testing.T) {
	hevcIDR := []byte{0x26, 0x01, 0xaf, 0x08, 0x40, 0x00, 0x7c, 0x31, 0x55, 0x90} // IDR_W_RADL
	hevcTrail := []byte{0x02, 0x01, 0xd0, 0x0b, 0x27, 0x4f, 0x92}                 // TRAIL_R
	h := newHarnessCodec(t, true)
	h.begin()
	h.mac.packet(hevcIDR, h.mac.seq)
	h.mac.seq++
	if u := recvUnit(t, h.s); len(u) != 1 || !bytes.Equal(u[0], hevcIDR) {
		t.Fatalf("IDR 访问单元不符：%x", u)
	}
	// 分片包（FU，类型 49）：S 包带起始位，E 包带结束位；重组后头部还原成 TRAIL_R。
	fu := func(flags byte, body []byte) []byte {
		return append([]byte{49 << 1, 0x01, flags | 1}, body...)
	}
	h.mac.ts += 3000
	hdr := func(marker bool) *rtp.Header {
		return &rtp.Header{Version: 2, Marker: marker, PayloadType: 100, SequenceNumber: h.mac.seq, Timestamp: h.mac.ts, SSRC: h.mac.ssrc}
	}
	send := func(marker bool, payload []byte) {
		raw, err := hdr(marker).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		pkt, err := h.mac.enc.EncryptRTP(nil, append(raw, payload...), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.mac.out.WriteToUDP(pkt, h.mac.to); err != nil {
			t.Fatal(err)
		}
		h.mac.seq++
	}
	send(false, fu(0x80, hevcTrail[2:4]))
	send(true, fu(0x40, hevcTrail[4:]))
	if u := recvUnit(t, h.s); len(u) != 1 || !bytes.Equal(u[0], hevcTrail) {
		t.Fatalf("分片访问单元不符：%x", u)
	}
	if st := h.s.Stats(); st.Units != 2 {
		t.Fatalf("Units = %d", st.Units)
	}
}

func TestHasKeyframe(t *testing.T) {
	h264IDR, h264P := []byte{0x65, 1}, []byte{0x41, 1}
	hevcIDR, hevcCRA, hevcTrail := []byte{0x26, 1, 0}, []byte{0x2a, 1, 0}, []byte{0x02, 1, 0}
	for _, c := range []struct {
		name string
		unit hpmedia.AccessUnit
		hevc bool
		want bool
	}{
		{"H.264 IDR", hpmedia.AccessUnit{h264IDR}, false, true},
		{"H.264 P", hpmedia.AccessUnit{h264P}, false, false},
		{"HEVC IDR", hpmedia.AccessUnit{hevcIDR}, true, true},
		{"HEVC CRA", hpmedia.AccessUnit{hevcTrail, hevcCRA}, true, true},
		{"HEVC TRAIL", hpmedia.AccessUnit{hevcTrail}, true, false},
		{"HEVC 不按 H.264 判", hpmedia.AccessUnit{h264IDR}, true, false},
	} {
		if got := hasKeyframe(c.unit, c.hevc); got != c.want {
			t.Errorf("%s：得到 %v", c.name, got)
		}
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
	s, err := New(Config{Remote: netip.MustParseAddr("127.0.0.1"), SendMedia: func([]byte) error { return nil }})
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
	if err := h.s.Feed(layoutUpdate(64, 48)); err != nil { // 尺寸不变的布局不再发 0x1c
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
	s, _ := New(Config{Remote: netip.MustParseAddr("127.0.0.1"), SendMedia: func([]byte) error { return errors.New("boom") }})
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

func answerUpdate() session.Update {
	return session.Update{Media: []hpmedia.Reply{{Kind: hpmedia.ReplyAnswer}}}
}

func (h *harness) counts() (offers, displays int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.offers), len(h.displays)
}

func feed(t *testing.T, s *Stream, u session.Update) {
	t.Helper()
	if err := s.Feed(u); err != nil {
		t.Fatal(err)
	}
}

// 0x1c 里视频 offer 的像素尺寸无法直接读出，这里只比较消息本身：同一个 Offers 在同尺寸下生成的 0x1c
// 与初始 offer 字节一致（密钥、SSRC、UUID 不变）。
func TestResizeFlow(t *testing.T) {
	h := newHarness(t, [2]int{1920, 1080})
	h.begin() // 初始布局 64×48
	if o, d := h.counts(); o != 1 || d != 0 {
		t.Fatalf("初始：0x1c %d，0x1d %d", o, d)
	}
	feed(t, h.s, answerUpdate())
	if o, d := h.counts(); o != 1 || d != 1 {
		t.Fatalf("应答后：0x1c %d，0x1d %d", o, d)
	}
	h.mu.Lock()
	msg := h.displays[0]
	h.mu.Unlock()
	be := binary.BigEndian
	d := msg[0x0c:]
	if be.Uint32(d[0x7a:]) != 1 || be.Uint32(d[0x7e:]) != 4 || be.Uint32(d[0x9c:]) != 1920 || be.Uint32(d[0x9c+4:]) != 1080 {
		t.Fatal("动态 0x1d 的字段不符")
	}
	if h.s.Stats().Resizes != 1 {
		t.Fatal("Resizes 应为 1")
	}
	feed(t, h.s, layoutUpdate(1920, 1080))
	if o, d := h.counts(); o != 2 || d != 1 {
		t.Fatalf("布局后：0x1c %d，0x1d %d", o, d)
	}
	h.mu.Lock()
	if bytes.Equal(h.offers[0], h.offers[1]) {
		t.Error("再发的 0x1c 应带新尺寸")
	}
	if !bytes.Equal(h.offers[0][0x14:0x24], h.offers[1][0x14:0x24]) || !bytes.Equal(h.offers[0][0x24:0x80], h.offers[1][0x24:0x80]) {
		t.Error("再发的 0x1c 应沿用 UUID 和音频密钥")
	}
	h.mu.Unlock()
	feed(t, h.s, layoutUpdate(1920, 1080))
	feed(t, h.s, answerUpdate())
	feed(t, h.s, answerUpdate())
	if o, d := h.counts(); o != 2 || d != 1 {
		t.Fatalf("重复后：0x1c %d，0x1d %d", o, d)
	}
	st := h.s.Stats()
	if st.Offers != 2 || st.Answers != 3 || st.LayoutW != 1920 || st.LayoutH != 1080 || st.Stage != "已应答" {
		t.Fatalf("计数不符：%+v", st)
	}
}

func TestResizeMacPicksOtherSize(t *testing.T) {
	h := newHarness(t, [2]int{1920, 1080})
	h.begin()
	feed(t, h.s, answerUpdate())
	feed(t, h.s, layoutUpdate(1600, 900))
	feed(t, h.s, layoutUpdate(1600, 900))
	if o, d := h.counts(); o != 2 || d != 1 {
		t.Fatalf("0x1c %d，0x1d %d", o, d)
	}
	if st := h.s.Stats(); st.LayoutW != 1600 || st.LayoutH != 900 {
		t.Fatalf("布局尺寸 %+v", st)
	}
}

func TestNoResizeWhenDisabled(t *testing.T) {
	h := newHarness(t)
	h.begin()
	feed(t, h.s, answerUpdate())
	if _, d := h.counts(); d != 0 || h.s.Stats().Resizes != 0 {
		t.Fatal("未配置时不应发 0x1d")
	}
	// 请求尺寸与 offer 尺寸相同也不发。
	h2 := newHarness(t, [2]int{64, 48})
	h2.begin()
	feed(t, h2.s, answerUpdate())
	if _, d := h2.counts(); d != 0 {
		t.Fatal("尺寸相同不应发 0x1d")
	}
	// SendDisplay 为 nil 时不发。
	h3 := newHarness(t, [2]int{1920, 1080})
	h3.s.cfg.SendDisplay = nil
	h3.begin()
	feed(t, h3.s, answerUpdate())
	if h3.s.Stats().Resizes != 0 {
		t.Fatal("SendDisplay 为 nil 时不应发 0x1d")
	}
}

func TestResizeSendFailureReturned(t *testing.T) {
	h := newHarness(t, [2]int{1920, 1080})
	h.s.cfg.SendDisplay = func([]byte) error { return errors.New("boom") }
	h.begin()
	if err := h.s.Feed(answerUpdate()); err == nil || !strings.Contains(err.Error(), "显示配置") {
		t.Fatalf("应返回发送错误：%v", err)
	}
}

// 重新 offer 后 Mac 换 SSRC：视频继续，PLI 发给新 SSRC，RR 不中断。
func TestReofferNewSSRC(t *testing.T) {
	h := newHarness(t, [2]int{1920, 1080})
	h.begin()
	h.mac.frame(true, 1)
	recvUnit(t, h.s)
	readUntil := func(what string, ok func(buf []byte) bool) {
		t.Helper()
		_ = h.mac.conn.SetReadDeadline(time.Now().Add(4 * time.Second))
		buf := make([]byte, 2048)
		for {
			n, _, err := h.mac.conn.ReadFromUDP(buf)
			if err != nil {
				t.Fatalf("等待%s：%v", what, err)
			}
			if ok(buf[:n]) {
				return
			}
		}
	}
	// 视频腿的 RR：认证后的 RTCP 类型 201。音频腿的报文用别的密钥，认证失败被跳过。
	isVideoRR := func(b []byte) bool {
		if !hpmedia.IsRTCP(b) {
			return false
		}
		typ, err := h.wire.RTCP(b)
		return err == nil && typ == 201
	}
	readUntil("重新 offer 前的 RR", isVideoRR)
	feed(t, h.s, answerUpdate())
	feed(t, h.s, layoutUpdate(1920, 1080))
	readUntil("重新 offer 后的 RR", isVideoRR)

	h.mac.ssrc, h.mac.seq = 0x12345678, 5000
	h.mac.frame(true, 2)
	if u := recvUnit(t, h.s); u[0][1] != 2 {
		t.Fatalf("新 SSRC 的访问单元不符：%x", u)
	}
	h.mac.frame(false, 3)
	if u := recvUnit(t, h.s); u[0][1] != 3 {
		t.Fatalf("新 SSRC 的 P 帧不符：%x", u)
	}
	vk := h.s.offers.VideoKeys()
	dec, err := srtp.CreateContext(vk.ViewerToServer[:32], vk.ViewerToServer[32:], srtp.ProtectionProfileAes256CmHmacSha1_80)
	if err != nil {
		t.Fatal(err)
	}
	h.s.RequestKeyframe()
	readUntil("新 SSRC 的 PLI", func(b []byte) bool {
		if !hpmedia.IsRTCP(b) {
			return false
		}
		plain, err := dec.DecryptRTCP(nil, b, nil)
		if err != nil || len(plain) < 12 || plain[1] != 206 {
			return false
		}
		return binary.BigEndian.Uint32(plain[8:]) == 0x12345678
	})
}

// displaySize 取第 i 条 0x1d 的第一个模式尺寸。
func (h *harness) displaySize(i int) [2]int {
	h.mu.Lock()
	defer h.mu.Unlock()
	d := h.displays[i][0x0c:]
	be := binary.BigEndian
	return [2]int{int(be.Uint32(d[0x9c:])), int(be.Uint32(d[0x9c+4:]))}
}

func TestResizeBeforeAnswerUsesWant(t *testing.T) {
	h := newHarness(t, [2]int{1920, 1080})
	h.begin()
	if err := h.s.Resize(1280, 720); err != nil {
		t.Fatal(err)
	}
	if _, d := h.counts(); d != 0 {
		t.Fatal("应答前不应发 0x1d")
	}
	feed(t, h.s, answerUpdate())
	if _, d := h.counts(); d != 1 || h.displaySize(0) != [2]int{1280, 720} {
		t.Fatalf("应答后应发 1280x720：%d", d)
	}
}

func TestResizeAfterAnswerEachOnce(t *testing.T) {
	h := newHarness(t, [2]int{1920, 1080})
	h.begin()
	feed(t, h.s, answerUpdate()) // 兜底 1920x1080
	feed(t, h.s, layoutUpdate(1920, 1080))
	if err := h.s.Resize(1600, 900); err != nil {
		t.Fatal(err)
	}
	feed(t, h.s, layoutUpdate(1600, 900))
	feed(t, h.s, layoutUpdate(1600, 900))
	if err := h.s.Resize(1280, 720); err != nil {
		t.Fatal(err)
	}
	feed(t, h.s, layoutUpdate(1280, 720))
	feed(t, h.s, layoutUpdate(1280, 720))
	o, d := h.counts()
	if d != 3 || o != 4 {
		t.Fatalf("0x1c %d，0x1d %d", o, d)
	}
	if h.displaySize(1) != [2]int{1600, 900} || h.displaySize(2) != [2]int{1280, 720} {
		t.Fatal("0x1d 尺寸不符")
	}
	if h.s.Stats().Resizes != 3 {
		t.Fatalf("Resizes %d", h.s.Stats().Resizes)
	}
}

func TestResizeDedupByRequest(t *testing.T) {
	h := newHarness(t, [2]int{1920, 1080})
	h.begin()
	feed(t, h.s, answerUpdate())
	for i := 0; i < 3; i++ {
		_ = h.s.Resize(1280, 720)
	}
	if _, d := h.counts(); d != 2 {
		t.Fatalf("同尺寸重复应只发一次：%d", d)
	}
	// 请求 3840x2400，Mac 截断为 3840x2160，再请求同尺寸不发。
	_ = h.s.Resize(3840, 2400)
	feed(t, h.s, layoutUpdate(3840, 2160))
	_ = h.s.Resize(3840, 2400)
	if _, d := h.counts(); d != 3 {
		t.Fatalf("截断后重复请求不应再发：%d", d)
	}
}

func TestResizeAfterCloseOrNoSender(t *testing.T) {
	h := newHarness(t, [2]int{1920, 1080})
	h.begin()
	feed(t, h.s, answerUpdate())
	_ = h.s.Close()
	if err := h.s.Resize(1000, 700); err != nil {
		t.Fatal(err)
	}
	if _, d := h.counts(); d != 1 {
		t.Fatalf("Close 后不应发：%d", d)
	}
	h2 := newHarness(t)
	h2.s.cfg.SendDisplay = nil
	h2.begin()
	feed(t, h2.s, answerUpdate())
	if err := h2.s.Resize(1000, 700); err != nil {
		t.Fatal(err)
	}
	if _, d := h2.counts(); d != 0 {
		t.Fatal("SendDisplay 为 nil 不应发")
	}
}

func TestResizeConcurrentWithFeed(t *testing.T) {
	h := newHarness(t, [2]int{1920, 1080})
	h.begin()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			_ = h.s.Resize(640+8*i, 480+8*i)
		}
	}()
	feed(t, h.s, answerUpdate())
	for i := 0; i < 50; i++ {
		feed(t, h.s, layoutUpdate(640+8*i, 480+8*i))
	}
	<-done
}

// 音频腿认证 SRTP：合法包计 AudioRTP，篡改包计 AudioAuthFail，换 SSRC 后继续计数。
func TestAudioLegAuth(t *testing.T) {
	h := newHarness(t)
	h.begin()
	ak := h.s.offers.AudioKeys()
	enc, err := srtp.CreateContext(ak.ServerToViewer[:32], ak.ServerToViewer[32:], srtp.ProtectionProfileAes256CmHmacSha1_80)
	if err != nil {
		t.Fatal(err)
	}
	to := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(h.mac.audio)}
	send := func(ssrc uint32, seq uint16, tamper bool) {
		hdr := &rtp.Header{Version: 2, PayloadType: 101, SequenceNumber: seq, Timestamp: uint32(seq) * 480, SSRC: ssrc}
		raw, err := hdr.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		pkt, err := enc.EncryptRTP(nil, append(raw, 1, 2, 3, 4, 5, 6), nil)
		if err != nil {
			t.Fatal(err)
		}
		if tamper {
			pkt[len(pkt)-1] ^= 0xff
		}
		if _, err := h.mac.out.WriteToUDP(pkt, to); err != nil {
			t.Fatal(err)
		}
	}
	for seq := uint16(1); seq <= 3; seq++ {
		send(0x1111, seq, false)
	}
	send(0x1111, 4, true)
	waitFor(t, "音频计数", func() bool {
		st := h.s.Stats()
		return st.AudioRTP == 3 && st.AudioAuthFail == 1 && st.AudioDatagrams == 4
	})
	// 换 SSRC 后继续计数。
	send(0x2222, 1, false)
	send(0x2222, 2, false)
	waitFor(t, "换 SSRC 后计数", func() bool {
		st := h.s.Stats()
		return st.AudioRTP == 5 && st.AudioAuthFail == 1
	})
}

// audioSender 返回一个向音频腿发包的函数（PT 可指定）。
func audioSender(t *testing.T, h *harness) func(pt uint8, ssrc uint32, seq uint16, payload []byte) {
	t.Helper()
	ak := h.s.offers.AudioKeys()
	enc, err := srtp.CreateContext(ak.ServerToViewer[:32], ak.ServerToViewer[32:], srtp.ProtectionProfileAes256CmHmacSha1_80)
	if err != nil {
		t.Fatal(err)
	}
	to := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(h.mac.audio)}
	return func(pt uint8, ssrc uint32, seq uint16, payload []byte) {
		hdr := &rtp.Header{Version: 2, PayloadType: pt, SequenceNumber: seq, Timestamp: uint32(seq) * 480, SSRC: ssrc}
		raw, err := hdr.Marshal()
		if err != nil {
			t.Error(err)
			return
		}
		pkt, err := enc.EncryptRTP(nil, append(raw, payload...), nil)
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := h.mac.out.WriteToUDP(pkt, to); err != nil {
			t.Error(err)
		}
	}
}

// PT 101 的负载原样投递；其他 PT 不投递但仍计 AudioRTP。
func TestAudioDelivery(t *testing.T) {
	h := newHarness(t)
	h.begin()
	send := audioSender(t, h)
	send(96, 0x1111, 9, []byte{9, 9})
	send(101, 0x1111, 10, []byte{1, 2, 3})
	send(101, 0x1111, 11, []byte{4, 5})
	for _, want := range []struct {
		seq  uint16
		data []byte
	}{{10, []byte{1, 2, 3}}, {11, []byte{4, 5}}} {
		select {
		case u := <-h.s.Audio():
			if u.Seq != want.seq || u.SSRC != 0x1111 || !bytes.Equal(u.Data, want.data) {
				t.Fatalf("单元不符：%+v", u)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("等音频单元超时")
		}
	}
	waitFor(t, "计数", func() bool { st := h.s.Stats(); return st.AudioRTP == 3 && st.AudioUnits == 2 })
	select {
	case u := <-h.s.Audio():
		t.Fatalf("不应收到：%+v", u)
	default:
	}
}

// 队列满时丢最旧的，接收循环不阻塞，计数溢出。
func TestAudioOverflowDropsOldest(t *testing.T) {
	h := newHarness(t)
	h.begin()
	send := audioSender(t, h)
	total := audioQueue + 8
	for i := 0; i < total; i++ {
		send(101, 0x1111, uint16(i), []byte{byte(i)})
	}
	waitFor(t, "溢出", func() bool { st := h.s.Stats(); return st.AudioUnits == uint64(total) })
	if st := h.s.Stats(); st.AudioOverflow != 8 {
		t.Fatalf("AudioOverflow = %d", st.AudioOverflow)
	}
	u := <-h.s.Audio()
	if u.Seq != 8 {
		t.Fatalf("最旧应为 8，得到 %d", u.Seq)
	}
}

func TestAudioClosedOnClose(t *testing.T) {
	h := newHarness(t)
	h.begin()
	_ = h.s.Close()
	waitFor(t, "channel 关闭", func() bool {
		select {
		case _, ok := <-h.s.Audio():
			return !ok
		default:
			return false
		}
	})
}

func TestAudioClosedWithoutFeed(t *testing.T) {
	s, err := New(Config{Remote: netip.MustParseAddr("127.0.0.1"), SendMedia: func([]byte) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if _, ok := <-s.Audio(); ok {
		t.Fatal("应已关闭")
	}
}

// 两台模拟 Mac 使用相同的源 IP、端口、SSRC 和序号，只有会话密钥不同。
func TestSharedMediaPorts(t *testing.T) {
	first, second := newHarness(t), newHarness(t)
	second.mac.audio, second.mac.video, second.mac.to = first.mac.audio, first.mac.video, first.mac.to
	first.begin()
	second.begin()
	sendA, sendB := audioSender(t, first), audioSender(t, second)
	check := func(h *harness, tag byte) {
		t.Helper()
		if u := recvUnit(t, h.s); len(u) != 1 || !bytes.Equal(u[0], []byte{0x65, tag}) {
			t.Fatalf("视频归属错误 %x", u)
		}
		select {
		case u := <-h.s.Audio():
			if !bytes.Equal(u.Data, []byte{tag}) {
				t.Fatalf("音频归属错误 %x", u.Data)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("等待音频超时")
		}
	}
	first.mac.frame(true, 1)
	second.mac.frame(true, 2)
	sendB(audioPT, 23, 1, []byte{2})
	sendA(audioPT, 23, 1, []byte{1})
	check(first, 1)
	check(second, 2)
	if err := first.s.Close(); err != nil {
		t.Fatal(err)
	}
	second.mac.frame(true, 3)
	sendB(audioPT, 23, 2, []byte{3})
	check(second, 3)
	second.s.RequestKeyframe()
	buf := make([]byte, 1500)
	_ = second.mac.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		n, src, err := second.mac.conn.ReadFromUDP(buf)
		if err != nil {
			t.Fatal(err)
		}
		if typ, err := second.wire.RTCP(buf[:n]); err == nil && typ == 206 && src.Port == int(second.mac.video) {
			break
		}
	}
	if err := second.s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, port := range []uint16{first.mac.audio, first.mac.video} {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{Port: int(port)})
		if err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
	}
}
