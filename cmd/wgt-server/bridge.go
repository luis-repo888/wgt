package main

import (
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/net/ipv4"

	"wgt/internal/auth"
	"wgt/internal/transport"
)

const (
	// udpBatchSize 是一次 recvmmsg 最多取出的包数。
	udpBatchSize = 64

	// udpReadBufferSize 大于 WireGuard 可配置的最大 MTU（9000）加头部，每个包都放得下。
	udpReadBufferSize = 16 << 10
)

// bridge 把每条 WebSocket 连接桥接到内核 WireGuard 的 UDP 端口。
// 每条连接独占一个本地 UDP socket，内核 WG 靠源端口区分客户端，漫游时也会自动更新端点。
type bridge struct {
	// verifier 在 SIGHUP 重载用户列表时整体替换。
	verifier atomic.Pointer[auth.Verifier]
	path     string

	// wireGuardAddr 固定为本机 WG 地址，桥接不接受任何其他目的地址，避免成为开放代理。
	wireGuardAddr netip.AddrPort

	now func() time.Time
}

// ServeHTTP 校验路径和 token；失败一律返回 404，由 nginx 换成与其他不存在路径完全相同的页面。
func (b *bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != b.path {
		http.NotFound(w, r)
		return
	}

	userID, err := b.verifier.Load().Verify(r.Header.Get(auth.TokenHeader), b.now())
	if err != nil {
		// 不记录 token 本身，只记录失败原因和来源。
		slog.Warn("auth rejected", "remote", clientAddr(r), "reason", err)
		http.NotFound(w, r)
		return
	}

	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		slog.Warn("websocket accept failed", "user", userID, "error", err)
		return
	}

	packetConn := transport.NewPacketConn(ws)
	defer packetConn.Close()

	udpConn, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(b.wireGuardAddr))
	if err != nil {
		slog.Error("dial wireguard failed", "error", err)
		return
	}
	defer udpConn.Close()

	slog.Info("client connected", "user", userID, "remote", clientAddr(r), "local_udp", udpConn.LocalAddr().String())
	started := time.Now()

	err = pump(packetConn, udpConn)
	slog.Info("client disconnected", "user", userID, "duration", time.Since(started).Round(time.Second), "reason", err)
}

// pump 在 WebSocket 和 UDP 之间双向转发；任一方向出错就关闭两端，让另一方向也退出。
func pump(packetConn *transport.PacketConn, udpConn *net.UDPConn) error {
	var wg sync.WaitGroup
	var closeOnce sync.Once
	errs := make(chan error, 2)

	closeBoth := func() {
		packetConn.Close()
		udpConn.Close()
	}

	wg.Add(2)

	go func() {
		defer wg.Done()
		errs <- forwardWebSocketToUDP(packetConn, udpConn)
		closeOnce.Do(closeBoth)
	}()

	go func() {
		defer wg.Done()
		errs <- forwardUDPToWebSocket(udpConn, packetConn)
		closeOnce.Do(closeBoth)
	}()

	wg.Wait()
	return <-errs
}

// forwardWebSocketToUDP 把消息中的每个包逐个写给内核 WireGuard。
func forwardWebSocketToUDP(packetConn *transport.PacketConn, udpConn *net.UDPConn) error {
	message := make([]byte, transport.MaxMessageReadSize)
	for {
		n, err := packetConn.ReadMessage(message)
		if err != nil {
			return err
		}

		rest := message[:n]
		for len(rest) > 0 {
			var packet []byte
			packet, rest, err = transport.NextRecord(rest)
			if err != nil {
				return err
			}

			if _, err := udpConn.Write(packet); err != nil {
				return err
			}
		}
	}
}

// forwardUDPToWebSocket 用 recvmmsg 一次取出所有已到达的包，打包成一条消息发出。
func forwardUDPToWebSocket(udpConn *net.UDPConn, packetConn *transport.PacketConn) error {
	batchConn := ipv4.NewPacketConn(udpConn)

	messages := make([]ipv4.Message, udpBatchSize)
	for i := range messages {
		messages[i].Buffers = [][]byte{make([]byte, udpReadBufferSize)}
	}
	packets := make([][]byte, 0, udpBatchSize)

	for {
		count, err := batchConn.ReadBatch(messages, 0)
		if err != nil {
			return err
		}

		packets = packets[:0]
		for _, message := range messages[:count] {
			packets = append(packets, message.Buffers[0][:message.N])
		}

		if err := packetConn.WritePackets(packets); err != nil {
			return err
		}
	}
}

// clientAddr 优先使用 nginx 传来的 X-Real-IP，只用于日志。
func clientAddr(r *http.Request) string {
	realIP := r.Header.Get("X-Real-IP")
	if realIP != "" {
		return realIP
	}

	return r.RemoteAddr
}
