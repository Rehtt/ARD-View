package audioout

import (
	"testing"
	"time"
)

func pcmMs(ms int) []int16 { return make([]int16, ms*SampleRate/1000*Channels) }

func TestPrebuffer(t *testing.T) {
	var q queue
	q.push(pcmMs(50))
	if got := q.take(1<<20, 0); got != nil {
		t.Fatalf("攒够 60 ms 前不应出数据，得到 %d", len(got))
	}
	q.push(pcmMs(10))
	if got := q.take(1<<20, 0); len(got) != samplesOf(prebuffer) {
		t.Fatalf("得到 %d 个样本", len(got))
	}
}

func TestPrebufferCountsInflight(t *testing.T) {
	var q queue
	q.push(pcmMs(10))
	if got := q.take(1<<20, samplesOf(prebuffer)); len(got) == 0 {
		t.Fatal("设备内的数据应计入预缓冲")
	}
}

func TestTakeRespectsMax(t *testing.T) {
	var q queue
	q.push(pcmMs(100))
	if got := q.take(1001, 0); len(got) != 1000 {
		t.Fatalf("应按声道对齐到 1000，得到 %d", len(got))
	}
}

func TestCatchUp(t *testing.T) {
	var q queue
	pcm := pcmMs(250)
	for i := range pcm {
		pcm[i] = int16(i)
	}
	q.push(pcm)
	got := q.take(1<<20, 0)
	if len(got) != samplesOf(prebuffer) {
		t.Fatalf("应降到 60 ms，得到 %d", len(got))
	}
	// 保留的是最新的数据。
	if want := int16(len(pcm) - len(got)); got[0] != want {
		t.Fatalf("应丢最旧的：got[0]=%d want %d", got[0], want)
	}
}

func TestCatchUpCountsInflight(t *testing.T) {
	var q queue
	q.push(pcmMs(100))
	// 设备里还有 150 ms：共 250 ms，丢到 60 ms 总量，队列只剩 0。
	if got := q.take(1<<20, samplesOf(150*time.Millisecond)); len(got) != 0 {
		t.Fatalf("得到 %d", len(got))
	}
}

func TestUnderrunRebuffers(t *testing.T) {
	var q queue
	q.push(pcmMs(60))
	if len(q.take(1<<20, 0)) == 0 {
		t.Fatal("应开始播放")
	}
	if q.take(1<<20, 0) != nil || q.playing {
		t.Fatal("欠载后应回到未播放")
	}
	q.push(pcmMs(20))
	if q.take(1<<20, 0) != nil {
		t.Fatal("欠载后应重新攒 60 ms")
	}
	q.push(pcmMs(40))
	if len(q.take(1<<20, 0)) == 0 {
		t.Fatal("攒够后应出数据")
	}
}

func TestPlayingTakesSmallChunks(t *testing.T) {
	var q queue
	q.push(pcmMs(60))
	q.take(1<<20, 0)
	q.push(pcmMs(10))
	if len(q.take(1<<20, samplesOf(20*time.Millisecond))) == 0 {
		t.Fatal("播放中应直接出数据")
	}
}

func TestDurAndLen(t *testing.T) {
	if got := durOf(samplesOf(60 * time.Millisecond)); got != 60*time.Millisecond {
		t.Fatalf("durOf = %v", got)
	}
	var q queue
	q.push(make([]int16, 6))
	if q.len() != 6 {
		t.Fatalf("len = %d", q.len())
	}
}
