// Package audioout 播放 48 kHz 立体声 int16 PCM，不依赖 mygo。
// Windows 上用 waveOut 实现，其它平台 Open 返回错误。
package audioout

import "time"

// 播放格式。
const (
	SampleRate = 48000
	Channels   = 2
)

// Player 播放 48 kHz 立体声 int16 PCM。
type Player interface {
	// Write 追加交错 PCM；不阻塞。缓冲超过上限时丢掉最旧的数据追上来。
	Write(pcm []int16)
	// Buffered 返回已排队但还没播放完的时长（估计值）。
	Buffered() time.Duration
	Close() error
}
