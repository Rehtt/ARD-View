package ui

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Rehtt/ard-view/internal/audioout"
	"github.com/Rehtt/ard-view/internal/hpstream"
	"github.com/egoist/mygo/ui"
)

// audioRemote 在 hpRemote 之上再实现 audioSource；Close 与真实 Conn 一致，会关闭 Audio channel。
type audioRemote struct {
	*hpRemote
	audio     chan hpstream.AudioUnit
	closeAudo sync.Once
}

func (r *audioRemote) Audio() <-chan hpstream.AudioUnit { return r.audio }
func (r *audioRemote) Close() error {
	_ = r.hpRemote.Close()
	r.closeAudo.Do(func() { close(r.audio) })
	return nil
}

type fakeADec struct {
	closed atomic.Int32
}

func (d *fakeADec) Decode(_ []byte, dst []int16) ([]int16, error) {
	return append(dst, make([]int16, 960)...), nil
}
func (d *fakeADec) Close() { d.closed.Add(1) }

type fakePlayer struct {
	mu     sync.Mutex
	writes int // 收到的样本总数
	closed atomic.Int32
}

func (p *fakePlayer) Write(pcm []int16) {
	p.mu.Lock()
	p.writes += len(pcm)
	p.mu.Unlock()
}
func (p *fakePlayer) Buffered() time.Duration { return 10 * time.Millisecond }
func (p *fakePlayer) Close() error            { p.closed.Add(1); return nil }
func (p *fakePlayer) samples() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.writes
}

type audioEnv struct {
	decs      []*fakeADec
	decMu     sync.Mutex
	decErr    error
	player    *fakePlayer
	playerErr error
	opened    atomic.Int32
}

func (e *audioEnv) decoders() []*fakeADec {
	e.decMu.Lock()
	defer e.decMu.Unlock()
	return append([]*fakeADec(nil), e.decs...)
}

func useAudio(t *testing.T) *audioEnv {
	t.Helper()
	e := &audioEnv{player: &fakePlayer{}}
	oldD, oldO := newAudioDecoder, openAudio
	newAudioDecoder = func() (audioDecoder, error) {
		e.decMu.Lock()
		defer e.decMu.Unlock()
		if e.decErr != nil {
			return nil, e.decErr
		}
		d := &fakeADec{}
		e.decs = append(e.decs, d)
		return d, nil
	}
	openAudio = func() (audioout.Player, error) {
		e.opened.Add(1)
		if e.playerErr != nil {
			return nil, e.playerErr
		}
		return e.player, nil
	}
	t.Cleanup(func() { newAudioDecoder, openAudio = oldD, oldO })
	return e
}

func connectAudio(t *testing.T) (*ui.Tester, *audioRemote) {
	t.Helper()
	useDecoder(t, &fakeDecoder{w: 64, h: 48}, nil)
	tt, dialed, reply := setupWith(t, newFakeStore(hpProfile()))
	r := &audioRemote{hpRemote: newHPRemote(), audio: make(chan hpstream.AudioUnit, 4)}
	reply <- func() (Remote, error) { return r, nil }
	doubleClick(t, tt, "mac.local")
	waitDial(t, tt, dialed)
	until(t, tt, "会话视图", func() bool { return tt.HasExactText("断开") })
	return tt, r
}

func unit(ssrc uint32, seq uint16) hpstream.AudioUnit {
	return hpstream.AudioUnit{SSRC: ssrc, Seq: seq, Data: []byte{1}}
}

func TestAudioPlays(t *testing.T) {
	e := useAudio(t)
	tt, r := connectAudio(t)
	defer tt.Close()
	for i := 0; i < 5; i++ {
		r.audio <- unit(1, uint16(10+i))
	}
	until(t, tt, "5 个单元", func() bool { return e.player.samples() == 5*960 })
}

func TestAudioLossAndSSRCChange(t *testing.T) {
	e := useAudio(t)
	tt, r := connectAudio(t)
	defer tt.Close()
	r.audio <- unit(1, 10)
	r.audio <- unit(1, 12)  // 丢 1 个
	r.audio <- unit(2, 500) // 换 SSRC：不算丢包，重建解码器
	r.audio <- unit(2, 501)
	until(t, tt, "4 个单元", func() bool { return e.player.samples() == 4*960 })
	decs := e.decoders()
	if len(decs) != 2 || decs[0].closed.Load() != 1 || decs[1].closed.Load() != 0 {
		t.Fatalf("解码器应重建一次并关闭旧的：%d 个", len(decs))
	}
	toggleDebug(t, tt)
	until(t, tt, "诊断行", func() bool { return tt.HasText("声音 4/0/1 缓冲 10ms") })
}

func TestAudioOpenFailureDrains(t *testing.T) {
	e := useAudio(t)
	e.decErr = errors.New("缺少 avcodec-62.dll")
	tt, r := connectAudio(t)
	defer tt.Close()
	// 发送端不应阻塞：发的数量远大于 channel 容量。
	done := make(chan struct{})
	go func() {
		for i := 0; i < 50; i++ {
			r.audio <- unit(1, uint16(i))
		}
		close(done)
	}()
	until(t, tt, "发送完成", func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	})
	toggleDebug(t, tt)
	until(t, tt, "音频错误文字", func() bool { return tt.HasText("音频错误：缺少 avcodec-62.dll") })
	if !tt.HasExactText("断开") {
		t.Fatal("会话应仍在")
	}
	if e.opened.Load() != 0 {
		t.Fatal("解码器失败时不应打开播放器")
	}
}

func TestAudioPlayerFailureClosesDecoder(t *testing.T) {
	e := useAudio(t)
	e.playerErr = errors.New("没有声卡")
	tt, r := connectAudio(t)
	defer tt.Close()
	r.audio <- unit(1, 1)
	toggleDebug(t, tt)
	until(t, tt, "音频错误文字", func() bool { return tt.HasText("音频错误：没有声卡") })
	until(t, tt, "解码器关闭", func() bool {
		d := e.decoders()
		return len(d) == 1 && d[0].closed.Load() == 1
	})
}

func TestAudioClosedOnDisconnect(t *testing.T) {
	e := useAudio(t)
	tt, r := connectAudio(t)
	defer tt.Close()
	r.audio <- unit(1, 1)
	until(t, tt, "已播放", func() bool { return e.player.samples() == 960 })
	if err := tt.Click("断开"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "解码器和播放器已关闭", func() bool {
		d := e.decoders()
		return len(d) == 1 && d[0].closed.Load() == 1 && e.player.closed.Load() == 1
	})
}

func TestStandardSessionNoAudio(t *testing.T) {
	e := useAudio(t)
	tt, _ := connectOK(t)
	defer tt.Close()
	if len(e.decoders()) != 0 || e.opened.Load() != 0 {
		t.Fatal("标准会话不应打开音频")
	}
}

// 没有 audioSource 的高性能会话也不打开音频。
func TestHPWithoutAudioSource(t *testing.T) {
	e := useAudio(t)
	tt, _, _ := connectHP(t, &fakeDecoder{w: 64, h: 48})
	defer tt.Close()
	if len(e.decoders()) != 0 || e.opened.Load() != 0 {
		t.Fatal("不应打开音频")
	}
}
