package input

import (
	"errors"
	"sync"

	"github.com/Rehtt/ard-view/internal/session"
)

// Sender 是实际发送鼠标事件的一端，*session.Session 满足它。
type Sender interface {
	SendPointer(mask uint8, x, y int) error
	SendScroll(dx, dy, x, y int) error
	SendKey(keysym uint32, down bool) error
}

type event struct {
	scroll bool
	key    bool // 键盘事件，不合并
	keysym uint32
	down   bool
	change bool // 按键状态变化的事件，不接受合并
	mask   uint8
	dx, dy int
	x, y   int
}

// Queue 把主线程产生的鼠标事件交给一个发送 goroutine，主线程入队从不阻塞。
type Queue struct {
	s        Sender
	mu       sync.Mutex
	events   []event
	closed   bool
	lastMask uint8         // 最近入队的指针事件的 mask
	notify   chan struct{} // 容量 1：有新事件
	done     chan struct{} // Close 时关闭
}

func NewQueue(s Sender) *Queue {
	return &Queue{s: s, notify: make(chan struct{}, 1), done: make(chan struct{})}
}

// Pointer 入队一个指针事件。与队尾同为 Pointer 且 mask 相同时，替换队尾坐标。
func (q *Queue) Pointer(mask uint8, x, y int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	// 按键状态变化的事件（按下、抬起）自身不可被合并，也不吸收后面的移动。
	change := mask != q.lastMask
	q.lastMask = mask
	if n := len(q.events); !change && n > 0 && !q.events[n-1].scroll && !q.events[n-1].key && !q.events[n-1].change && q.events[n-1].mask == mask {
		q.events[n-1].x, q.events[n-1].y = x, y
	} else {
		q.events = append(q.events, event{mask: mask, change: change, x: x, y: y})
	}
	q.wake()
}

// Scroll 入队一个滚轮事件，不合并。
func (q *Queue) Scroll(dx, dy, x, y int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.events = append(q.events, event{scroll: true, dx: dx, dy: dy, x: x, y: y})
	q.wake()
}

// Key 入队一个键盘事件，不合并。它前后的指针事件也不会跨过它合并。
func (q *Queue) Key(keysym uint32, down bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.events = append(q.events, event{key: true, keysym: keysym, down: down})
	q.wake()
}

// wake 调用时必须持有 q.mu。
func (q *Queue) wake() {
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

// Run 依次发送输入，跳过本地拒绝的事件。关闭队列时返回 nil，写入失败时返回该错误。
func (q *Queue) Run() error {
	for {
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			return nil
		}
		var ev event
		have := len(q.events) > 0
		if have {
			ev = q.events[0]
			q.events = q.events[1:]
		}
		q.mu.Unlock()
		if !have {
			select {
			case <-q.notify:
			case <-q.done:
				return nil
			}
			continue
		}
		if err := q.send(ev); err != nil && !errors.Is(err, session.ErrInvalidInput) {
			return err
		}
	}
}

func (q *Queue) send(ev event) error {
	if ev.key {
		return q.s.SendKey(ev.keysym, ev.down)
	}
	for {
		var err error
		if ev.scroll {
			err = q.s.SendScroll(ev.dx, ev.dy, ev.x, ev.y)
		} else {
			err = q.s.SendPointer(ev.mask, ev.x, ev.y)
		}
		outside, ok := errors.AsType[*session.PointOutsideError](err)
		if !ok || outside.Bounds.Empty() {
			return err
		}
		// 读线程可能已缩小桌面。用新边界重发同一事件，以免丢失拖拽中的按键抬起。
		ev.x = max(outside.Bounds.Min.X, min(ev.x, outside.Bounds.Max.X-1))
		ev.y = max(outside.Bounds.Min.Y, min(ev.y, outside.Bounds.Max.Y-1))
	}
}

// Close 停止队列；之后入队的事件被丢弃。可重复调用。
func (q *Queue) Close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.closed {
		q.closed = true
		q.events = nil
		close(q.done)
	}
}
