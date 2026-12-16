package input

import (
	"errors"
	"image"
	"sync"
	"testing"

	"github.com/Rehtt/ard-view/internal/session"
)

type call struct {
	scroll bool
	key    bool // 键盘：a 为 keysym，b 为 1 表示按下
	a, b   int  // 指针：mask, 0；滚轮：dx, dy
	x, y   int
}

type fakeSender struct {
	mu    sync.Mutex
	calls []call
	err   error
}

func (f *fakeSender) SendPointer(mask uint8, x, y int) error {
	f.mu.Lock()
	f.calls = append(f.calls, call{a: int(mask), x: x, y: y})
	err := f.err
	f.mu.Unlock()
	return err
}

func (f *fakeSender) SendScroll(dx, dy, x, y int) error {
	f.mu.Lock()
	f.calls = append(f.calls, call{scroll: true, a: dx, b: dy, x: x, y: y})
	err := f.err
	f.mu.Unlock()
	return err
}

func (f *fakeSender) SendKey(keysym uint32, down bool) error {
	f.mu.Lock()
	b := 0
	if down {
		b = 1
	}
	f.calls = append(f.calls, call{key: true, a: int(keysym), b: b})
	err := f.err
	f.mu.Unlock()
	return err
}

func (f *fakeSender) got() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}

// runAll 先入队再启动 Run，最后用坐标 -1 的哨兵滚轮事件确认全部发完，再 Close。
func runAll(t *testing.T, enqueue func(q *Queue)) []call {
	t.Helper()
	f := &fakeSender{}
	q := NewQueue(f)
	enqueue(q)
	// 不能先 Close（会丢弃事件），所以让 Sender 在收到哨兵后再 Close。
	q.Scroll(0, 0, -1, -1)
	done := make(chan error, 1)
	go func() { done <- q.Run() }()
	for {
		c := f.got()
		if n := len(c); n > 0 && c[n-1].x == -1 {
			q.Close()
			break
		}
		if len(done) > 0 {
			break
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	c := f.got()
	return c[:len(c)-1]
}

func equal(a, b []call) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestOrderKept(t *testing.T) {
	got := runAll(t, func(q *Queue) {
		q.Pointer(0, 1, 1)
		q.Scroll(0, 5, 1, 1)
		q.Scroll(0, 5, 1, 1)
		q.Pointer(1, 1, 1)
	})
	want := []call{{a: 0, x: 1, y: 1}, {scroll: true, b: 5, x: 1, y: 1}, {scroll: true, b: 5, x: 1, y: 1}, {a: 1, x: 1, y: 1}}
	if !equal(got, want) {
		t.Fatalf("得到 %+v", got)
	}
}

func TestMovesMerged(t *testing.T) {
	got := runAll(t, func(q *Queue) {
		for i := 0; i < 10; i++ {
			q.Pointer(0, i, i*2)
		}
	})
	want := []call{{a: 0, x: 9, y: 18}}
	if !equal(got, want) {
		t.Fatalf("得到 %+v", got)
	}
}

func TestMaskChangeNotMerged(t *testing.T) {
	got := runAll(t, func(q *Queue) {
		q.Pointer(0, 1, 1)
		q.Pointer(0, 2, 2)
		q.Pointer(1, 2, 2)
		q.Pointer(1, 3, 3)
		q.Pointer(1, 4, 4)
		q.Pointer(0, 4, 4)
	})
	want := []call{{a: 0, x: 2, y: 2}, {a: 1, x: 2, y: 2}, {a: 1, x: 4, y: 4}, {a: 0, x: 4, y: 4}}
	if !equal(got, want) {
		t.Fatalf("得到 %+v", got)
	}
}

func TestScrollBreaksMerge(t *testing.T) {
	got := runAll(t, func(q *Queue) {
		q.Pointer(0, 1, 1)
		q.Scroll(0, 1, 1, 1)
		q.Pointer(0, 2, 2)
	})
	if len(got) != 3 {
		t.Fatalf("得到 %+v", got)
	}
}

func TestSendErrorStopsRun(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeSender{err: boom}
	q := NewQueue(f)
	q.Pointer(0, 1, 1)
	if err := q.Run(); err != boom {
		t.Fatalf("得到 %v", err)
	}
}

type resizedSender struct {
	fakeSender
	bounds image.Rectangle
}

func (s *resizedSender) SendPointer(mask uint8, x, y int) error {
	if p := image.Pt(x, y); !p.In(s.bounds) {
		return &session.PointOutsideError{Point: p, Bounds: s.bounds}
	}
	return s.fakeSender.SendPointer(mask, x, y)
}

func (s *resizedSender) SendScroll(dx, dy, x, y int) error {
	if p := image.Pt(x, y); !p.In(s.bounds) {
		return &session.PointOutsideError{Point: p, Bounds: s.bounds}
	}
	if dy > 1000 {
		return session.ErrInvalidInput
	}
	return s.fakeSender.SendScroll(dx, dy, x, y)
}

func TestQueuedInputSurvivesResize(t *testing.T) {
	sender := &resizedSender{bounds: image.Rect(0, 0, 100, 80)}
	q := NewQueue(sender)
	q.Pointer(1, 3, 4)
	q.Pointer(0, 90, 70)
	q.Scroll(0, 2000, 0, 0)
	q.Scroll(0, 40, 1, 70)
	q.Key(0x61, true)
	sender.bounds = image.Rect(0, 0, 8, 6)
	// 键盘写入失败结束 Run，之前的本地校验错误应已处理。
	stop := errors.New("写入失败")
	q.s = &stopOnKey{Sender: sender, err: stop}
	if err := q.Run(); err != stop {
		t.Fatalf("期望最后的键盘写入错误，得到 %v", err)
	}
	want := []call{{a: 1, x: 3, y: 4}, {x: 7, y: 5}, {scroll: true, b: 40, x: 1, y: 5}}
	if got := sender.got(); !equal(got, want) {
		t.Fatalf("得到 %+v，期望 %+v", got, want)
	}
}

type stopOnKey struct {
	Sender
	err error
}

func (s *stopOnKey) SendKey(uint32, bool) error { return s.err }

func TestCloseStopsRun(t *testing.T) {
	f := &fakeSender{}
	q := NewQueue(f)
	done := make(chan error, 1)
	go func() { done <- q.Run() }()
	q.Close()
	q.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	q.Pointer(1, 1, 1)
	q.Scroll(1, 1, 1, 1)
	if err := q.Run(); err != nil {
		t.Fatal(err)
	}
	if n := len(f.got()); n != 0 {
		t.Fatalf("Close 后不应发送，得到 %d 条", n)
	}
}

func TestConcurrentLastEventSent(t *testing.T) {
	f := &fakeSender{}
	q := NewQueue(f)
	done := make(chan error, 1)
	go func() { done <- q.Run() }()
	const n = 20000
	for i := 1; i <= n; i++ {
		q.Pointer(uint8(i/1000%2), i, i)
	}
	q.Scroll(0, 1, 7, 7)
	for {
		c := f.got()
		if len(c) > 0 && c[len(c)-1].scroll {
			break
		}
	}
	q.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	c := f.got()
	last := c[len(c)-2]
	if last.x != n {
		t.Fatalf("最后一个移动应为 %d，得到 %+v", n, last)
	}
}

func TestKeyMixedOrderKept(t *testing.T) {
	got := runAll(t, func(q *Queue) {
		q.Pointer(0, 1, 1)
		q.Key(0x61, true)
		q.Scroll(0, 5, 1, 1)
		q.Key(0x61, true) // 不合并，即使完全相同
		q.Key(0x61, false)
		q.Pointer(0, 2, 2)
	})
	want := []call{
		{a: 0, x: 1, y: 1}, {key: true, a: 0x61, b: 1}, {scroll: true, b: 5, x: 1, y: 1},
		{key: true, a: 0x61, b: 1}, {key: true, a: 0x61, b: 0}, {a: 0, x: 2, y: 2},
	}
	if !equal(got, want) {
		t.Fatalf("得到 %+v", got)
	}
}

func TestKeyBlocksPointerMerge(t *testing.T) {
	got := runAll(t, func(q *Queue) {
		q.Pointer(0, 1, 1)
		q.Pointer(0, 2, 2) // 与上一条合并
		q.Key(0xffe1, true)
		q.Pointer(0, 3, 3) // 不能并入 Key 之前的移动
		q.Pointer(0, 4, 4) // 与上一条合并
	})
	want := []call{{a: 0, x: 2, y: 2}, {key: true, a: 0xffe1, b: 1}, {a: 0, x: 4, y: 4}}
	if !equal(got, want) {
		t.Fatalf("得到 %+v", got)
	}
}

func TestKeyAfterCloseDropped(t *testing.T) {
	f := &fakeSender{}
	q := NewQueue(f)
	q.Close()
	q.Key(0x61, true)
	if err := q.Run(); err != nil {
		t.Fatal(err)
	}
	if n := len(f.got()); n != 0 {
		t.Fatalf("Close 后不应发送，得到 %d 条", n)
	}
}
