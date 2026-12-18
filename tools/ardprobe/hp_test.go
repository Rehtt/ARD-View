package main

import (
	"encoding/hex"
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
)

func layoutUpdate(w, h int) session.Update {
	return session.Update{Layout: &session.Layout{PixelWidth: w, PixelHeight: h}}
}

func portsUpdate(audio, video uint16) session.Update {
	return session.Update{Media: []hpmedia.Reply{{Kind: hpmedia.ReplyPorts, AudioPort: audio, VideoPort: video}}}
}

func TestFlowLayoutThenPorts(t *testing.T) {
	f := &hpFlow{}
	if _, o, err := f.feed(layoutUpdate(1920, 1080)); o != nil || err != nil {
		t.Fatalf("只有布局不应发 offer：%v %v", o, err)
	}
	_, o, err := f.feed(portsUpdate(5900, 5901))
	if err != nil || o == nil || *o != (hpOffer{w: 1920, h: 1080, audio: 5900, video: 5901}) {
		t.Fatalf("offer 指令不符：%+v %v", o, err)
	}
}

func TestFlowPortsThenLayout(t *testing.T) {
	f := &hpFlow{}
	if _, o, _ := f.feed(portsUpdate(5900, 5901)); o != nil {
		t.Fatal("只有端口不应发 offer")
	}
	_, o, _ := f.feed(layoutUpdate(1280, 720))
	if o == nil || o.w != 1280 || o.h != 720 || o.audio != 5900 || o.video != 5901 {
		t.Fatalf("offer 指令不符：%+v", o)
	}
}

func TestFlowOfferOnlyOnce(t *testing.T) {
	f := &hpFlow{}
	_, _, _ = f.feed(layoutUpdate(1920, 1080))
	_, o, _ := f.feed(portsUpdate(5900, 5901))
	if o == nil {
		t.Fatal("应发 offer")
	}
	notes, o, _ := f.feed(portsUpdate(6000, 6001))
	if o != nil {
		t.Fatal("第二条 message 1 不应再发 offer")
	}
	if len(notes) == 0 {
		t.Fatal("第二条 message 1 应有提示")
	}
	if _, o, _ = f.feed(layoutUpdate(800, 600)); o != nil {
		t.Fatal("之后的布局也不应再发 offer")
	}
}

func TestFlowSameUpdateBoth(t *testing.T) {
	f := &hpFlow{}
	u := layoutUpdate(1920, 1080)
	u.Media = portsUpdate(1, 2).Media
	if _, o, _ := f.feed(u); o == nil {
		t.Fatal("同一条更新里布局和端口都有，应发 offer")
	}
}

func TestFlowAnswerAndError(t *testing.T) {
	f := &hpFlow{}
	_, _, _ = f.feed(session.Update{Media: []hpmedia.Reply{{Kind: hpmedia.ReplyAnswer}}})
	if !f.answered {
		t.Fatal("应记下应答")
	}
	_, _, err := f.feed(session.Update{Media: []hpmedia.Reply{{Kind: hpmedia.ReplyError, ErrKind: 1, ErrSub: 2}}})
	var refused errMacRefused
	if !errors.As(err, &refused) || refused.kind != 1 || refused.sub != 2 || !strings.Contains(err.Error(), "1/2") {
		t.Fatalf("message 3 应返回错误：%v", err)
	}
}

func TestVerdict(t *testing.T) {
	cases := []struct {
		f        hpFlow
		ok, dgs  uint64
		pass     bool
		contains string
	}{
		{hpFlow{haveLayout: true, havePorts: true, answered: true}, 3, 5, true, "通过"},
		{hpFlow{}, 0, 0, false, "布局"},
		{hpFlow{haveLayout: true}, 0, 0, false, "message 1"},
		{hpFlow{haveLayout: true, havePorts: true}, 0, 0, false, "应答"},
		{hpFlow{haveLayout: true, havePorts: true, answered: true}, 0, 0, false, "一个 UDP 包都没收到"},
		{hpFlow{haveLayout: true, havePorts: true, answered: true}, 0, 4, false, "认证失败"},
	}
	for i, c := range cases {
		pass, reason := hpVerdict(&c.f, c.ok, c.dgs)
		if pass != c.pass || !strings.Contains(reason, c.contains) {
			t.Errorf("用例 %d：%v %q", i, pass, reason)
		}
	}
}

// 没有 message 1 时，runHP 在 -hp-wait 到期后以"没收到 message 1"失败，且不泄漏 goroutine。
func TestRunHPTimeout(t *testing.T) {
	stop := make(chan struct{})
	var once sync.Once
	io_ := hpIO{
		read: func() (session.Update, error) {
			<-stop
			return session.Update{}, errors.New("中断")
		},
		sendConfig: func([]byte) error { t.Error("不应发 offer"); return nil },
		interrupt:  func() { once.Do(func() { close(stop) }) },
	}
	err := runHP(io_, hpOptions{codec: hpmedia.H264, wait: 100 * time.Millisecond, remoteIP: netip.MustParseAddr("127.0.0.1"), passRTP: 30}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "布局") {
		t.Fatalf("期望没收到布局，得到 %v", err)
	}
}

// 回环自测：端口公告和布局到齐后发出 offer，本机绑定 UDP；没有真 Mac，结果应为"一个 UDP 包都没收到"。
func TestRunHPLoopback(t *testing.T) {
	audio, video := freeUDPPort(t), freeUDPPort(t)
	updates := make(chan session.Update, 2)
	updates <- layoutUpdate(1920, 1080)
	updates <- portsUpdate(audio, video)
	stop := make(chan struct{})
	var once sync.Once
	var sent int
	io_ := hpIO{
		read: func() (session.Update, error) {
			select {
			case u := <-updates:
				return u, nil
			case <-stop:
				return session.Update{}, errors.New("中断")
			}
		},
		sendConfig: func(msg []byte) error {
			sent++
			if len(msg) == 0 || msg[0] != 0x1c {
				t.Errorf("0x1c 消息不符")
			}
			return nil
		},
		interrupt: func() { once.Do(func() { close(stop) }) },
	}
	var out strings.Builder
	err := runHP(io_, hpOptions{codec: hpmedia.H264, wait: 1500 * time.Millisecond, remoteIP: netip.MustParseAddr("127.0.0.1"), passRTP: 30}, &out)
	if err == nil || !strings.Contains(err.Error(), "应答") {
		t.Fatalf("期望没收到应答，得到 %v\n%s", err, out.String())
	}
	if sent != 1 {
		t.Fatalf("offer 发送次数 %d", sent)
	}
}

func freeUDPPort(t *testing.T) uint16 {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	return uint16(c.LocalAddr().(*net.UDPAddr).Port)
}

// dump 写出的字节等于各帧 AnnexB 的拼接；丢包计数并请求关键帧；写满后停止。
func TestH264DumpWritesAnnexB(t *testing.T) {
	var file, out strings.Builder
	var offerAt atomic.Int64
	var want []byte
	var doneCalls int
	d := newVideoDump(hpmedia.H264)
	d.w, d.out, d.limit = &file, &out, 2
	d.offerAt, d.wantKey, d.done = &offerAt, new(atomic.Bool), func() { doneCalls++ }
	hdr := func(seq uint16, ts uint32) hpmedia.RTPHeader {
		return hpmedia.RTPHeader{PayloadType: 123, Marker: true, Sequence: seq, Timestamp: ts, SSRC: 1}
	}
	idr := []byte{0x25, 0xb8, 0x00, 0x40}
	p := []byte{0x21, 0xe0, 0x08}
	d.packet(hdr(1, 0), idr)
	want = append(want, hpmedia.AnnexB(hpmedia.AccessUnit{idr})...)
	d.packet(hdr(3, 10), p) // 序号 2 丢了
	if d.lost != 1 || !d.wantKey.Load() {
		t.Fatalf("应记丢包并请求关键帧：%d", d.lost)
	}
	d.packet(hdr(4, 20), idr)
	want = append(want, hpmedia.AnnexB(hpmedia.AccessUnit{idr})...)
	d.packet(hdr(5, 30), idr) // 已写满，忽略
	if file.String() != string(want) || d.frames != 2 || d.written != int64(len(want)) || doneCalls != 1 {
		t.Fatalf("写出不符：frames=%d written=%d done=%d", d.frames, d.written, doneCalls)
	}
	if !strings.Contains(out.String(), "首帧") {
		t.Fatalf("缺首帧提示：%q", out.String())
	}
}

// HEVC 的 dump：FU 拼回完整 NAL，首帧从 SPS 读出尺寸和 codec 字符串。
func TestHEVCDumpWritesAnnexB(t *testing.T) {
	sps, err := hex.DecodeString("4201010408000003009e0800000300001e90041062cb255c995e02dc08080410000003001000000300a080")
	if err != nil {
		t.Fatal(err)
	}
	idr := []byte{0x26, 0x01, 0xaf, 0x08, 0x40, 0x00, 0x7c, 0x31}
	var file, out strings.Builder
	var offerAt atomic.Int64
	var doneCalls int
	d := newVideoDump(hpmedia.HEVC)
	d.w, d.out, d.limit = &file, &out, 1
	d.offerAt, d.wantKey, d.done = &offerAt, new(atomic.Bool), func() { doneCalls++ }
	hdr := func(seq uint16, marker bool) hpmedia.RTPHeader {
		return hpmedia.RTPHeader{PayloadType: 100, Marker: marker, Sequence: seq, Timestamp: 5, SSRC: 1}
	}
	d.packet(hdr(1, false), sps)
	// IDR 拆成两个 FU：起始片（S）和结束片（E），类型 19。
	d.packet(hdr(2, false), append([]byte{0x62, 0x01, 0x80 | 19}, idr[2:5]...))
	d.packet(hdr(3, true), append([]byte{0x62, 0x01, 0x40 | 19}, idr[5:]...))
	want := hpmedia.AnnexB(hpmedia.AccessUnit{sps, idr})
	if file.String() != string(want) || d.frames != 1 || doneCalls != 1 {
		t.Fatalf("写出不符：%x frames=%d done=%d", file.String(), d.frames, doneCalls)
	}
	if !strings.Contains(out.String(), "64×48") || !strings.Contains(out.String(), "hev1.4.10.L30.9E.8") {
		t.Fatalf("首帧提示不符：%q", out.String())
	}
}

func TestCheckDump(t *testing.T) {
	if checkDump(true, "", "hevc", 60) != nil {
		t.Error("没开 -hp-dump 不应报错")
	}
	if checkDump(true, "a.h265", "hevc", 60) != nil {
		t.Error("hevc 合法")
	}
	if checkDump(true, "a.bin", "vp9", 60) == nil {
		t.Error("未知编码应报错")
	}
	if checkDump(false, "a.h265", "hevc", 60) == nil {
		t.Error("hevc 缺 -hp 应报错")
	}
	if checkDump(false, "a.h264", "h264", 60) == nil {
		t.Error("缺 -hp 应报错")
	}
	if checkDump(true, "a.h264", "h264", 0) == nil {
		t.Error("帧数为零应报错")
	}
	if checkDump(true, "a.h264", "h264", 60) != nil {
		t.Error("合法组合不应报错")
	}
}
