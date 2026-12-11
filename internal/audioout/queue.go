package audioout

import "time"

// 缓冲策略（延迟优先）。
const (
	prebuffer = 60 * time.Millisecond  // 开始播放前攒够的时长，也是追帧后保留的时长
	maxQueued = 200 * time.Millisecond // 已排队（含设备内）超过它就丢最旧的 PCM
)

// samplesOf 把时长换算成交错样本数。
func samplesOf(d time.Duration) int {
	return int(d*SampleRate/time.Second) * Channels
}

// durOf 把交错样本数换算成时长。
func durOf(n int) time.Duration {
	return time.Duration(n/Channels) * time.Second / SampleRate
}

// queue 是等待送入设备的 PCM 队列，带预缓冲和追帧策略。不是并发安全的，由调用方加锁。
type queue struct {
	buf     []int16
	playing bool // 已过预缓冲；欠载后回到 false
}

// push 追加 PCM。
func (q *queue) push(pcm []int16) { q.buf = append(q.buf, pcm...) }

// len 返回队列里的样本数。
func (q *queue) len() int { return len(q.buf) }

// take 取出最多 max 个样本（按声道对齐），返回的切片只在下次调用 push/take 前有效。
// inflight 是已在设备里、还没播完的样本数。规则：
//   - 队列加设备内超过 maxQueued 时，丢掉队列里最旧的数据，直到降回 prebuffer（或队列为空）；
//   - 未播放时，队列加设备内攒够 prebuffer 才开始出数据；
//   - 已播放但队列和设备都空了（欠载），回到未播放，等下次重新攒。
func (q *queue) take(max, inflight int) []int16 {
	if total := len(q.buf) + inflight; total > samplesOf(maxQueued) {
		drop := total - samplesOf(prebuffer)
		if drop > len(q.buf) {
			drop = len(q.buf)
		}
		drop -= drop % Channels
		q.buf = q.buf[:copy(q.buf, q.buf[drop:])]
	}
	if q.playing && len(q.buf) == 0 && inflight == 0 {
		q.playing = false
	}
	if !q.playing {
		if len(q.buf)+inflight < samplesOf(prebuffer) {
			return nil
		}
		q.playing = true
	}
	n := len(q.buf)
	if n > max {
		n = max
	}
	n -= n % Channels
	out := q.buf[:n]
	q.buf = q.buf[n:]
	return out
}
