//go:build windows

package audioout

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	winmm                = windows.NewLazySystemDLL("winmm.dll")
	procWaveOutOpen      = winmm.NewProc("waveOutOpen")
	procWaveOutPrepare   = winmm.NewProc("waveOutPrepareHeader")
	procWaveOutUnprepare = winmm.NewProc("waveOutUnprepareHeader")
	procWaveOutWrite     = winmm.NewProc("waveOutWrite")
	procWaveOutReset     = winmm.NewProc("waveOutReset")
	procWaveOutClose     = winmm.NewProc("waveOutClose")
)

const (
	waveMapper    = 0xFFFFFFFF // WAVE_MAPPER
	callbackNull  = 0          // CALLBACK_NULL：不用回调，轮询 WHDR_DONE
	waveFormatPCM = 1
	whdrDone      = 0x1 // WHDR_DONE

	numBlocks    = 8
	blockFrames  = SampleRate / 50 // 每块 20 ms
	blockSamples = blockFrames * Channels
	blockBytes   = blockSamples * 2

	// WAVEFORMATEX（mmreg.h，#pragma pack(1)，共 18 字节）：
	//   0 wFormatTag u16 | 2 nChannels u16 | 4 nSamplesPerSec u32 | 8 nAvgBytesPerSec u32
	//   12 nBlockAlign u16 | 14 wBitsPerSample u16 | 16 cbSize u16
	// Go 里用 [18]byte 手工编码，避免 uint32 字段带来的对齐填充。
	waveFormatSize = 18

	// WAVEHDR（mmeapi.h，64 位，共 48 字节）：
	//   0 lpData ptr | 8 dwBufferLength u32 | 12 dwBytesRecorded u32 | 16 dwUser uintptr
	//   24 dwFlags u32 | 28 dwLoops u32 | 32 lpNext ptr | 40 reserved uintptr
	// 32 位下偏移不同，这里只支持 64 位（Windows 版只构建 amd64/arm64）。
	hdrSize     = 48
	hdrOffLen   = 8
	hdrOffFlags = 24
)

// player 是 waveOut 实现。
//
// 内存固定：WAVEHDR 和数据块放在 VirtualAlloc 分配的非 Go 内存里（一整块：先是 numBlocks 个
// WAVEHDR，再是 numBlocks 个数据块）。Go 的 GC 不会移动或回收它，设备使用期间地址稳定，
// 且比 runtime.Pinner 少一层“必须在 Close 前 Unpin”的约束。Close 时 VirtualFree。
type player struct {
	h    uintptr // HWAVEOUT
	mem  uintptr // VirtualAlloc 的基址
	base unsafe.Pointer

	mu       sync.Mutex
	q        queue
	next     int            // 下一个要填的块
	lens     [numBlocks]int // 每块已提交的样本数
	prepared [numBlocks]bool

	wake      chan struct{}
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
}

// Open 打开默认输出设备。
func Open() (Player, error) {
	size := numBlocks * (hdrSize + blockBytes)
	mem, err := windows.VirtualAlloc(0, uintptr(size), windows.MEM_COMMIT|windows.MEM_RESERVE, windows.PAGE_READWRITE)
	if err != nil {
		return nil, fmt.Errorf("audioout: 分配缓冲：%w", err)
	}
	p := &player{
		mem: mem, base: *(*unsafe.Pointer)(unsafe.Pointer(&mem)),
		wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}),
	}
	var f [waveFormatSize]byte
	le16 := func(o int, v uint16) { f[o], f[o+1] = byte(v), byte(v>>8) }
	le32 := func(o int, v uint32) { le16(o, uint16(v)); le16(o+2, uint16(v>>16)) }
	le16(0, waveFormatPCM)
	le16(2, Channels)
	le32(4, SampleRate)
	le32(8, SampleRate*Channels*2)
	le16(12, Channels*2)
	le16(14, 16)
	le16(16, 0)
	r, _, _ := procWaveOutOpen.Call(uintptr(unsafe.Pointer(&p.h)), waveMapper, uintptr(unsafe.Pointer(&f[0])), 0, 0, callbackNull)
	if r != 0 {
		_ = windows.VirtualFree(mem, 0, windows.MEM_RELEASE)
		return nil, fmt.Errorf("audioout: waveOutOpen 失败（错误码 %d）", r)
	}
	for i := 0; i < numBlocks; i++ {
		hdr := p.hdr(i)
		*(*unsafe.Pointer)(hdr) = p.data(i)                         // lpData
		*(*uint32)(unsafe.Add(hdr, hdrOffLen)) = uint32(blockBytes) // dwBufferLength
		r, _, _ := procWaveOutPrepare.Call(p.h, uintptr(hdr), hdrSize)
		if r != 0 {
			_ = p.release()
			return nil, fmt.Errorf("audioout: waveOutPrepareHeader 失败（错误码 %d）", r)
		}
		p.prepared[i] = true
	}
	go p.loop()
	return p, nil
}

func (p *player) hdr(i int) unsafe.Pointer { return unsafe.Add(p.base, i*hdrSize) }
func (p *player) data(i int) unsafe.Pointer {
	return unsafe.Add(p.base, numBlocks*hdrSize+i*blockBytes)
}

// busy 报告块 i 是否已提交且设备还没播完。
func (p *player) busy(i int) bool {
	if p.lens[i] == 0 {
		return false
	}
	flags := atomic.LoadUint32((*uint32)(unsafe.Add(p.hdr(i), hdrOffFlags)))
	return flags&whdrDone == 0
}

// inflight 返回设备里还没播完的样本数；调用方持有 mu。
func (p *player) inflight() int {
	n := 0
	for i := range p.lens {
		if p.busy(i) {
			n += p.lens[i]
		}
	}
	return n
}

// Write 追加 PCM 并唤醒填充 goroutine；不阻塞。超限的丢弃在填充时按 queue 策略处理。
func (p *player) Write(pcm []int16) {
	if len(pcm) == 0 {
		return
	}
	p.mu.Lock()
	p.q.push(pcm)
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *player) Buffered() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return durOf(p.q.len() + p.inflight())
}

// loop 把队列里的 PCM 填进空闲块并提交。没数据时不写静音，让设备自然欠载。
func (p *player) loop() {
	defer close(p.done)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-p.stop:
			return
		case <-p.wake:
		case <-tick.C:
		}
		p.fill()
	}
}

func (p *player) fill() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for {
		// 即使没有空闲块也要先过一遍 take，让追帧策略生效。
		i := p.next
		free := !p.busy(i)
		max := blockSamples
		if !free {
			max = 0
		}
		pcm := p.q.take(max, p.inflight())
		if len(pcm) == 0 {
			return
		}
		dst := unsafe.Slice((*int16)(p.data(i)), blockSamples)
		copy(dst, pcm)
		hdr := p.hdr(i)
		*(*uint32)(unsafe.Add(hdr, hdrOffLen)) = uint32(len(pcm) * 2)
		p.lens[i] = len(pcm)
		// 提交前清掉 WHDR_DONE；waveOutWrite 会重新设置标志。
		atomic.StoreUint32((*uint32)(unsafe.Add(hdr, hdrOffFlags)), 0x2) // WHDR_PREPARED
		r, _, _ := procWaveOutWrite.Call(p.h, uintptr(hdr), hdrSize)
		if r != 0 {
			p.lens[i] = 0
			return
		}
		p.next = (i + 1) % numBlocks
	}
}

// release 复位设备、释放头和内存；只在 loop 已停止后调用。
func (p *player) release() error {
	procWaveOutReset.Call(p.h)
	for i := 0; i < numBlocks; i++ {
		if p.prepared[i] {
			procWaveOutUnprepare.Call(p.h, uintptr(p.hdr(i)), hdrSize)
		}
	}
	r, _, _ := procWaveOutClose.Call(p.h)
	err := windows.VirtualFree(p.mem, 0, windows.MEM_RELEASE)
	if r != 0 {
		return fmt.Errorf("audioout: waveOutClose 失败（错误码 %d）", r)
	}
	return err
}

// Close 停止填充 goroutine，waveOutReset、逐块 Unprepare、waveOutClose；可重复调用。
func (p *player) Close() error {
	p.closeOnce.Do(func() {
		close(p.stop)
		<-p.done
		p.closeErr = p.release()
	})
	return p.closeErr
}
