package hpstream

import (
	"net"
	"net/netip"
	"sync"
)

// 同一本机端口只有一个读取者。订阅回调同步完成认证与非阻塞投递，
// 退订返回后，该会话即可安全关闭自己的媒体队列。
var ports = struct {
	sync.Mutex
	byNumber map[uint16]*sharedPort
}{byNumber: make(map[uint16]*sharedPort)}

type sharedPort struct {
	*net.UDPConn
	mu   sync.Mutex
	legs map[*leg]struct{}
}

func subscribe(port uint16, l *leg) error {
	ports.Lock()
	defer ports.Unlock()
	p := ports.byNumber[port]
	if p == nil {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{Port: int(port)})
		if err != nil {
			return err
		}
		_ = conn.SetReadBuffer(4 << 20)
		p = &sharedPort{UDPConn: conn, legs: make(map[*leg]struct{})}
		ports.byNumber[port] = p
		go p.read()
	}
	p.mu.Lock()
	l.conn, l.port = p, port
	p.legs[l] = struct{}{}
	p.mu.Unlock()
	return nil
}

func (l *leg) unsubscribe() {
	ports.Lock()
	defer ports.Unlock()
	p := l.conn
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.legs[l]; !ok {
		return
	}
	delete(p.legs, l)
	if len(p.legs) == 0 {
		_ = p.Close()
		delete(ports.byNumber, l.port)
	}
}

func (p *sharedPort) read() {
	buf := make([]byte, 64<<10)
	for {
		n, from, err := p.ReadFromUDPAddrPort(buf)
		if err != nil {
			return
		}
		p.dispatch(from.Addr().Unmap(), buf[:n])
	}
}

func (p *sharedPort) dispatch(from netip.Addr, data []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for l := range p.legs {
		if l.remote == from && l.receive(data) {
			l.count(len(data), false, false)
			return
		}
	}
	// 无法归属的数据报只作为诊断。同一端口上其他会话的合法包不计入。
	for l := range p.legs {
		l.count(len(data), l.remote != from, true)
	}
}
