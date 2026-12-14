package wsbind

import (
	"context"
	"log/slog"
	"net"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"wgt/internal/transport"
)

const (
	dialTimeout = 15 * time.Second

	// pingInterval 要小于 nginx 的 proxy_read_timeout，同时用来尽快发现半开连接。
	pingInterval = 15 * time.Second
	pingTimeout  = 10 * time.Second

	// 未连通时缓存少量包（主要是 WireGuard 握手），连上后立即补发，
	// 否则要等 WireGuard 5 秒后重传握手。超过 maxPendingAge 的包已无意义，直接丢弃。
	maxPendingPackets = 16
	maxPendingAge     = 3 * time.Second
)

// session 是一次 Open 到 Close 之间的状态：后台循环负责拨号、保活和重连，
// 连通后 receive/send 直接使用当前连接，不经过额外的队列拷贝。
type session struct {
	dialConfig transport.DialConfig
	lastErr    *errorHolder

	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	active *activeConn

	// ready 在有可用连接时被关闭；连接失效后换成新的 channel。
	ready chan struct{}

	pending []pendingPacket

	// inbox 是接收缓冲区，inboxRest 是上一条消息中还没交给 wireguard-go 的部分。
	// 只有 receive 使用它们，而 wireguard-go 对每个 ReceiveFunc 只用一个 goroutine 调用，无需加锁。
	inbox     []byte
	inboxRest []byte
}

// pendingPacket 是未连通期间缓存的包。
type pendingPacket struct {
	data     []byte
	queuedAt time.Time
}

// activeConn 是一条已建立的连接；done 在它失效时关闭，通知后台循环重连。
type activeConn struct {
	packetConn *transport.PacketConn
	done       chan struct{}
	dropOnce   sync.Once
}

func newSession(dialConfig transport.DialConfig, lastErr *errorHolder) *session {
	ctx, cancel := context.WithCancel(context.Background())
	return &session{
		dialConfig: dialConfig,
		lastErr:    lastErr,
		ctx:        ctx,
		cancel:     cancel,
		ready:      make(chan struct{}),
		inbox:      make([]byte, transport.MaxMessageReadSize),
	}
}

// run 是后台连接循环：拨号失败按退避重试，连接成功后保活直到它失效。
func (s *session) run() {
	attempt := 0
	for s.ctx.Err() == nil {
		active, err := s.dial()
		if err != nil {
			s.lastErr.set(err)
			slog.Warn("wss dial failed", "attempt", attempt, "error", err)
			s.sleep(transport.NextBackoff(attempt))
			attempt++
			continue
		}

		attempt = 0
		s.lastErr.set(nil)
		slog.Info("wss connected")

		s.publish(active)
		s.keepAlive(active)
	}
}

func (s *session) dial() (*activeConn, error) {
	ctx, cancel := context.WithTimeout(s.ctx, dialTimeout)
	defer cancel()

	packetConn, err := transport.Dial(ctx, s.dialConfig)
	if err != nil {
		return nil, err
	}

	return &activeConn{
		packetConn: packetConn,
		done:       make(chan struct{}),
	}, nil
}

// publish 把新连接设为当前连接，唤醒等待中的 receive。
func (s *session) publish(active *activeConn) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.ctx.Err() != nil {
		active.packetConn.Close()
		return
	}

	s.active = active
	close(s.ready)
	s.flushPendingLocked(active)
}

// flushPendingLocked 在持有 mu 时补发缓存的包，保证它们排在新包之前。
func (s *session) flushPendingLocked(active *activeConn) {
	var fresh [][]byte
	for _, packet := range s.pending {
		if time.Since(packet.queuedAt) <= maxPendingAge {
			fresh = append(fresh, packet.data)
		}
	}
	s.pending = nil

	if len(fresh) == 0 {
		return
	}

	if err := active.packetConn.WritePackets(fresh); err != nil {
		slog.Warn("flush pending packets failed", "error", err)
	}
}

// keepAlive 定期 ping，直到连接失效或 session 关闭。
func (s *session) keepAlive(active *activeConn) {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-active.done:
			return
		case <-s.ctx.Done():
			s.drop(active, nil)
			return
		case <-ticker.C:
		}

		ctx, cancel := context.WithTimeout(s.ctx, pingTimeout)
		err := active.packetConn.Ping(ctx)
		cancel()

		if err != nil {
			s.drop(active, err)
			return
		}
	}
}

// drop 让连接失效：只处理一次，之后 receive 等待下一条连接。
func (s *session) drop(active *activeConn, reason error) {
	active.dropOnce.Do(func() {
		s.mu.Lock()
		if s.active == active {
			s.active = nil
			s.ready = make(chan struct{})
		}
		s.mu.Unlock()

		if reason != nil && s.ctx.Err() == nil {
			s.lastErr.set(reason)
			slog.Warn("wss connection lost", "error", reason)
		}

		active.packetConn.Close()
		close(active.done)
	})
}

// waitConn 阻塞直到有可用连接；session 关闭时返回 net.ErrClosed。
func (s *session) waitConn() (*activeConn, error) {
	for {
		s.mu.Lock()
		active, ready := s.active, s.ready
		s.mu.Unlock()

		if active != nil {
			return active, nil
		}

		select {
		case <-ready:
		case <-s.ctx.Done():
			return nil, net.ErrClosed
		}
	}
}

// receive 是交给 wireguard-go 的 ReceiveFunc：一条消息里可能有多个包，
// 本次装不下的留在 inboxRest，下次调用优先交付。
func (s *session) receive(packets [][]byte, sizes []int, eps []conn.Endpoint) (int, error) {
	for len(s.inboxRest) == 0 {
		if err := s.readMessage(); err != nil {
			return 0, err
		}
	}

	count := 0
	for count < len(packets) && len(s.inboxRest) > 0 {
		packet, rest, err := transport.NextRecord(s.inboxRest)
		if err != nil {
			// 格式错误说明连接已不可信，丢掉剩余内容，等下一条消息。
			s.inboxRest = nil
			break
		}

		sizes[count] = copy(packets[count], packet)
		eps[count] = serverEndpoint{}
		s.inboxRest = rest
		count++
	}

	return count, nil
}

// readMessage 阻塞读取下一条消息到 inbox；连接出错时换下一条连接继续等，session 关闭时返回 net.ErrClosed。
func (s *session) readMessage() error {
	for {
		active, err := s.waitConn()
		if err != nil {
			return err
		}

		n, err := active.packetConn.ReadMessage(s.inbox)
		if err != nil {
			s.drop(active, err)
			if s.ctx.Err() != nil {
				return net.ErrClosed
			}
			continue
		}

		s.inboxRest = s.inbox[:n]
		return nil
	}
}

// send 在没有连接时把包放进有限的缓存，缓存满了就丢包并返回错误，
// wireguard-go 只会在 verbose 日志里记录。
func (s *session) send(bufs [][]byte) error {
	s.mu.Lock()
	active := s.active
	if active == nil {
		err := s.queueLocked(bufs)
		s.mu.Unlock()
		return err
	}
	s.mu.Unlock()

	if err := active.packetConn.WritePackets(bufs); err != nil {
		s.drop(active, err)
		return err
	}

	return nil
}

// queueLocked 复制包内容后缓存，因为 wireguard-go 会复用 bufs 的内存。
func (s *session) queueLocked(bufs [][]byte) error {
	for _, buf := range bufs {
		if len(s.pending) >= maxPendingPackets {
			return errNotConnected
		}

		data := make([]byte, len(buf))
		copy(data, buf)
		s.pending = append(s.pending, pendingPacket{data: data, queuedAt: time.Now()})
	}

	return nil
}

func (s *session) isConnected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.active != nil
}

// sleep 等待 d，session 关闭时提前返回。
func (s *session) sleep(d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
	case <-s.ctx.Done():
	}
}

// close 结束后台循环并关闭当前连接。
func (s *session) close() {
	s.cancel()

	s.mu.Lock()
	active := s.active
	s.mu.Unlock()

	if active != nil {
		s.drop(active, nil)
	}
}
