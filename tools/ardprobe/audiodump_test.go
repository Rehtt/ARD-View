package main

import (
	"bytes"
	"errors"
	"github.com/Rehtt/ard-view/internal/session"
	"github.com/pion/rtp"
	"github.com/pion/srtp/v3"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rehtt/ard-view/internal/hpmedia"
)

// bare 构造裸负载（首字节避开 00 10）；withAU 构造带 AU-header 的负载。
func bare(n int) []byte {
	p := make([]byte, n)
	for i := range p {
		p[i] = byte(i + 0x21)
	}
	return p
}

func withAU(n int) []byte {
	p := make([]byte, 4+n)
	p[1] = 0x10
	p[2], p[3] = byte(n>>5), byte(n<<3)
	return p
}

func feedAudio(t *testing.T, payloads [][]byte) (*audioDump, *bytes.Buffer, *int) {
	t.Helper()
	var buf bytes.Buffer
	done := 0
	d := &audioDump{w: &buf, limit: len(payloads), done: func() { done++ }}
	for i, p := range payloads {
		d.packet(hpmedia.RTPHeader{PayloadType: 101, Timestamp: uint32(480 * i), SSRC: 7, Marker: i == 0}, p)
	}
	return d, &buf, &done
}

func TestAudioStatsBare(t *testing.T) {
	d, _, _ := feedAudio(t, [][]byte{bare(100), bare(120), bare(90)})
	if d.stats.auSingle != 0 || d.stats.auMulti != 0 {
		t.Fatalf("裸负载应判 0：%d %d", d.stats.auSingle, d.stats.auMulti)
	}
}

func TestAudioStatsAUHeader(t *testing.T) {
	d, _, done := feedAudio(t, [][]byte{withAU(100), withAU(120), withAU(90)})
	if d.stats.auSingle != 3 || d.stats.auMulti != 3 {
		t.Fatalf("带 AU-header 应判 3/3：%d %d", d.stats.auSingle, d.stats.auMulti)
	}
	if *done != 1 {
		t.Fatalf("写满应调用一次 done，实际 %d", *done)
	}
	// 多 AU：两个 AU 长度 10 和 20。
	p := append([]byte{0x00, 0x20, 0x00, 10 << 3, 0x00, 20 << 3}, make([]byte, 30)...)
	if !multiAU(p) || singleAU(p) {
		t.Fatal("多 AU 判定不符")
	}
}

func TestAudioStatsNumbers(t *testing.T) {
	d, _, _ := feedAudio(t, [][]byte{bare(100), bare(120), bare(80), bare(100)})
	d.packet(hpmedia.RTPHeader{PayloadType: 99}, bare(5)) // 写满后忽略
	s := &d.stats
	if s.units != 4 || s.minLen != 80 || s.maxLen != 120 || s.sumLen != 400 || s.markers != 1 || len(s.ssrcs) != 1 {
		t.Fatalf("统计不符：%+v", s)
	}
	if s.tsDiffs[480] != 3 {
		t.Fatalf("时间戳差值：%v", s.tsDiffs)
	}
	s.last = s.first.Add(time.Second)
	var out bytes.Buffer
	s.report(&out)
	for _, want := range []string{"单元 4", "最小 80，最大 120，平均 100.0", "480×3", "SSRC 个数：1", "0/4"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("报告缺 %q：\n%s", want, out.String())
		}
	}
}

func TestAudioDumpFileFormat(t *testing.T) {
	ps := [][]byte{bare(3), bare(200)}
	_, buf, _ := feedAudio(t, ps)
	data := buf.Bytes()
	for i, p := range ps {
		n := int(data[0])<<8 | int(data[1])
		if n != len(p) || !bytes.Equal(data[2:2+n], p) {
			t.Fatalf("第 %d 条读回不符", i)
		}
		data = data[2+n:]
	}
	if len(data) != 0 {
		t.Fatal("文件有多余字节")
	}
}

func TestAudioOtherPTSkipped(t *testing.T) {
	var buf bytes.Buffer
	d := &audioDump{w: &buf, limit: 1, done: func() {}}
	d.packet(hpmedia.RTPHeader{PayloadType: 96}, bare(10))
	if d.stats.units != 0 || d.stats.otherPT != 1 || buf.Len() != 0 {
		t.Fatal("其他 PT 不应写入")
	}
}

func TestCheckAudioDump(t *testing.T) {
	if checkAudioDump(false, "", 500) != nil || checkAudioDump(true, "a", 500) != nil {
		t.Error("合法组合不应报错")
	}
	if checkAudioDump(false, "a", 500) == nil || checkAudioDump(true, "a", 0) == nil {
		t.Error("缺 -hp 或单元数为零应报错")
	}
}

// repeatReader 产生确定的随机字节，让测试知道 runHP 内部生成的密钥。
type repeatReader struct{ n byte }

func (r *repeatReader) Read(p []byte) (int, error) {
	for i := range p {
		r.n++
		p[i] = r.n
	}
	return len(p), nil
}

func encryptor(t *testing.T, key [46]byte) *srtp.Context {
	t.Helper()
	c, err := srtp.CreateContext(key[:32], key[32:], srtp.ProtectionProfileAes256CmHmacSha1_80)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// 只开 -hp-audio-dump：音频 RTP 真的写进文件；视频包超过 passRTP 也不会提前结束。
func TestRunHPAudioOnlyDump(t *testing.T) {
	offers, err := hpmedia.NewOffers(hpmedia.H264, 1, &repeatReader{})
	if err != nil {
		t.Fatal(err)
	}
	audio, video := freeUDPPort(t), freeUDPPort(t)
	updates := make(chan session.Update, 2)
	updates <- layoutUpdate(1920, 1080)
	updates <- portsUpdate(audio, video)
	stop := make(chan struct{})
	var once sync.Once
	sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sock.Close() }()
	payload := []byte{9, 8, 7, 6, 5, 4, 3}
	send := func() {
		venc, aenc := encryptor(t, offers.VideoKeys().ServerToViewer), encryptor(t, offers.AudioKeys().ServerToViewer)
		emit := func(enc *srtp.Context, port uint16, pt uint8, ssrc uint32, seq uint16, body []byte) {
			hdr := &rtp.Header{Version: 2, PayloadType: pt, SequenceNumber: seq, Timestamp: uint32(seq) * 480, SSRC: ssrc}
			raw, _ := hdr.Marshal()
			pkt, err := enc.EncryptRTP(nil, append(raw, body...), nil)
			if err != nil {
				return
			}
			_, _ = sock.WriteToUDP(pkt, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)})
		}
		for seq := uint16(1); seq <= 50; seq++ { // 超过 passRTP
			emit(venc, video, 123, 1, seq, []byte{0x41, 1})
		}
		for seq := uint16(1); seq <= 100; seq++ {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			emit(aenc, audio, 101, 2, seq, payload)
		}
	}
	io_ := hpIO{
		read: func() (session.Update, error) {
			select {
			case u := <-updates:
				return u, nil
			case <-stop:
				return session.Update{}, errors.New("中断")
			}
		},
		sendConfig: func([]byte) error { go send(); return nil },
		interrupt:  func() { once.Do(func() { close(stop) }) },
	}
	path := filepath.Join(t.TempDir(), "a.bin")
	var out strings.Builder
	err = runHP(io_, hpOptions{codec: hpmedia.H264, wait: 5 * time.Second, remoteIP: netip.MustParseAddr("127.0.0.1"),
		passRTP: 30, audioDumpPath: path, audioMax: 5, rand: &repeatReader{}}, &out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rec := append([]byte{0, byte(len(payload))}, payload...)
	if len(data) != 5*len(rec) || !bytes.Equal(data[:len(rec)], rec) {
		t.Fatalf("文件内容不符，长度 %d\n%s", len(data), out.String())
	}
	if !strings.Contains(out.String(), "音频：单元 5") {
		t.Fatalf("缺音频统计：\n%s", out.String())
	}
}
