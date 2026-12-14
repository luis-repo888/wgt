// Package transport 负责客户端与服务端之间的 WSS 连接：
// uTLS 指纹、自签证书 pin、WebSocket 握手、按包收发和重连退避。
package transport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/coder/websocket"
)

var ErrMessageTooLarge = errors.New("message larger than buffer")

// scratchPool 复用发送时的编码缓冲区，WritePackets 可能被多个 goroutine 并发调用。
var scratchPool = sync.Pool{
	New: func() any {
		buf := make([]byte, 0, maxMessageSize)
		return &buf
	},
}

// PacketConn 在 WebSocket 上收发 WireGuard 包，消息格式见 framing.go。
// 客户端 Bind 和服务端桥接共用这一层。
//
// 收发都用 context.Background()：coder/websocket 在 ctx 取消时会直接关闭连接，
// 而热路径上不需要单独的超时，连接存活由 Ping 和上层关闭来控制。
type PacketConn struct {
	ws *websocket.Conn
}

// NewPacketConn 包装一条已经完成握手的 WebSocket 连接。
func NewPacketConn(ws *websocket.Conn) *PacketConn {
	ws.SetReadLimit(MaxMessageReadSize)
	return &PacketConn{ws: ws}
}

// ReadMessage 读取一条完整消息到 buf，返回消息长度，用 NextRecord 逐个取出其中的包。
// buf 至少要有 MaxMessageReadSize 大小；只能由一个 goroutine 调用。
func (c *PacketConn) ReadMessage(buf []byte) (int, error) {
	messageType, reader, err := c.ws.Reader(context.Background())
	if err != nil {
		return 0, err
	}

	if messageType != websocket.MessageBinary {
		return 0, fmt.Errorf("unexpected websocket message type %v", messageType)
	}

	return readFull(reader, buf)
}

// readFull 把一条消息读完；消息比 buf 长时返回 ErrMessageTooLarge。
func readFull(reader io.Reader, buf []byte) (int, error) {
	total := 0
	for total < len(buf) {
		n, err := reader.Read(buf[total:])
		total += n

		if errors.Is(err, io.EOF) {
			return total, nil
		}

		if err != nil {
			return total, err
		}
	}

	// buf 刚好写满，再读一个字节确认消息确实结束了。
	var probe [1]byte
	n, err := reader.Read(probe[:])
	if n > 0 {
		return total, ErrMessageTooLarge
	}

	if err != nil && !errors.Is(err, io.EOF) {
		return total, err
	}

	return total, nil
}

// WritePackets 把一批包打包成尽量少的消息发出，可以并发调用。
func (c *PacketConn) WritePackets(packets [][]byte) error {
	scratchPtr := scratchPool.Get().(*[]byte)
	defer scratchPool.Put(scratchPtr)

	messages, scratch, err := splitIntoMessages(*scratchPtr, packets)
	*scratchPtr = scratch[:0]
	if err != nil {
		return err
	}

	for _, message := range messages {
		if err := c.ws.Write(context.Background(), websocket.MessageBinary, message); err != nil {
			return err
		}
	}

	return nil
}

// Ping 发送 ping 并等待 pong，需要有 goroutine 同时在 ReadMessage；ctx 超时会关闭连接。
func (c *PacketConn) Ping(ctx context.Context) error {
	return c.ws.Ping(ctx)
}

// Close 立即关闭底层连接，不等待对端的 close 帧，用于出错和退出路径。
func (c *PacketConn) Close() error {
	return c.ws.CloseNow()
}
