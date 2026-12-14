// Package wsbind 实现 wireguard-go 的 conn.Bind，让 WireGuard 通过 WSS 连接收发包。
package wsbind

import (
	"errors"
	"net"
	"net/netip"
	"sync"

	"golang.zx2c4.com/wireguard/conn"

	"wgt/internal/transport"
)

var errNotConnected = errors.New("wss connection not established")

var _ conn.Bind = (*Bind)(nil)

// Bind 是客户端 Bind：对端只有服务器一个，连接断开时在后台按退避策略重连，
// 重连期间 Send 直接丢包，交给 WireGuard 和内层 TCP 自己重传。
//
// wireguard-go 在 device.Up 等时机会先 Close 再 Open，所以每次 Open 都新建一个 session，
// 旧 session 的接收函数在 Close 后返回 net.ErrClosed。
type Bind struct {
	dialConfig transport.DialConfig

	mu      sync.Mutex
	current *session

	// lastErr 跨 session 保留，GUI 断线后仍能看到最后一次失败原因。
	lastErr *errorHolder
}

// New 创建一个尚未连接的 Bind，真正拨号在 Open 里进行。
func New(dialConfig transport.DialConfig) *Bind {
	return &Bind{
		dialConfig: dialConfig,
		lastErr:    &errorHolder{},
	}
}

// Open 启动后台连接循环，返回唯一的接收函数；port 对 TCP 传输没有意义，原样返回。
func (b *Bind) Open(port uint16) ([]conn.ReceiveFunc, uint16, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.current != nil {
		return nil, 0, conn.ErrBindAlreadyOpen
	}

	s := newSession(b.dialConfig, b.lastErr)
	b.current = s
	go s.run()

	return []conn.ReceiveFunc{s.receive}, port, nil
}

// Close 停止重连循环并关闭当前连接；之后 receive 必须返回 net.ErrClosed，这是 conn.Bind 的约定。
func (b *Bind) Close() error {
	b.mu.Lock()
	s := b.current
	b.current = nil
	b.mu.Unlock()

	if s != nil {
		s.close()
	}

	return nil
}

// SetMark 不需要实现：防环路靠给服务器 IP 加排除路由，各平台做法一致，不依赖 fwmark。
func (b *Bind) SetMark(mark uint32) error {
	return nil
}

// Send 把一批 WireGuard 包逐个写成 WebSocket 消息。
func (b *Bind) Send(bufs [][]byte, ep conn.Endpoint) error {
	b.mu.Lock()
	s := b.current
	b.mu.Unlock()

	if s == nil {
		return net.ErrClosed
	}

	return s.send(bufs)
}

// ParseEndpoint 忽略配置里的 Endpoint 字符串，始终返回服务器端点。
func (b *Bind) ParseEndpoint(s string) (conn.Endpoint, error) {
	return serverEndpoint{}, nil
}

// BatchSize 返回每次收发的最大包数；同一批包会被打包进尽量少的 WebSocket 消息。
func (b *Bind) BatchSize() int {
	return conn.IdealBatchSize
}

// LastError 返回最近一次拨号或连接失败的原因，连接成功后清空。
func (b *Bind) LastError() error {
	return b.lastErr.get()
}

// IsConnected 表示当前是否有可用的 WSS 连接。
func (b *Bind) IsConnected() bool {
	b.mu.Lock()
	s := b.current
	b.mu.Unlock()

	return s != nil && s.isConnected()
}

// errorHolder 是一个并发安全的 error 容器。
type errorHolder struct {
	mu  sync.Mutex
	err error
}

func (h *errorHolder) set(err error) {
	h.mu.Lock()
	h.err = err
	h.mu.Unlock()
}

func (h *errorHolder) get() error {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.err
}

// serverEndpoint 表示唯一的对端（WSS 服务器）；wireguard-go 要求 Endpoint 可比较，空结构体满足。
type serverEndpoint struct{}

func (serverEndpoint) ClearSrc() {}

func (serverEndpoint) SrcToString() string { return "" }

func (serverEndpoint) DstToString() string { return "wss-server" }

func (serverEndpoint) DstToBytes() []byte { return []byte("wss-server") }

func (serverEndpoint) DstIP() netip.Addr { return netip.Addr{} }

func (serverEndpoint) SrcIP() netip.Addr { return netip.Addr{} }
