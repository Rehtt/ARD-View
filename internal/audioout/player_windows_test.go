//go:build windows

package audioout

import (
	"testing"
	"time"
)

// 冒烟测试：打开设备、写 100 ms 静音、关闭。没有声卡时跳过。
func TestWaveOutSmoke(t *testing.T) {
	p, err := Open()
	if err != nil {
		t.Skipf("无法打开 waveOut：%v", err)
	}
	p.Write(make([]int16, samplesOf(100*time.Millisecond)))
	if p.Buffered() <= 0 {
		t.Error("Buffered 应大于 0")
	}
	if err := p.Close(); err != nil {
		t.Error(err)
	}
	if err := p.Close(); err != nil {
		t.Error("重复 Close：", err)
	}
}
