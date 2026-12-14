package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"

	"wgt/internal/auth"
	"wgt/internal/transport"
	"wgt/internal/wsbind"
)

const testPath = "/ws-secret"

var testSecret = []byte("0123456789abcdef0123456789abcdef")

// startUDPEcho 冒充内核 WireGuard：把收到的 UDP 包原样发回去。
func startUDPEcho(t *testing.T) netip.AddrPort {
	t.Helper()

	udpConn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	t.Cleanup(func() { udpConn.Close() })

	go func() {
		buf := make([]byte, 65535)
		for {
			n, addr, err := udpConn.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			_, _ = udpConn.WriteToUDPAddrPort(buf[:n], addr)
		}
	}()

	return udpConn.LocalAddr().(*net.UDPAddr).AddrPort()
}

func startBridge(t *testing.T) *httptest.Server {
	t.Helper()

	server, _ := startBridgeWithState(t)
	return server
}

// startBridgeWithState 同时返回 bridge，供需要检查会话登记表的测试使用。
func startBridgeWithState(t *testing.T) (*httptest.Server, *bridge) {
	t.Helper()

	b := &bridge{
		path:          testPath,
		wireGuardAddr: startUDPEcho(t),
		registry:      newSessionRegistry(),
		now:           time.Now,
	}
	b.verifier.Store(auth.NewVerifier(map[string][]byte{"alice": testSecret}, time.Minute))

	server := httptest.NewServer(b)
	t.Cleanup(server.Close)
	return server, b
}

func wsURL(server *httptest.Server, path string) string {
	return strings.Replace(server.URL, "http://", "ws://", 1) + path
}

func signer(userID string, secret []byte) func() string {
	return func() string {
		var nonce [auth.NonceSize]byte
		copy(nonce[:], time.Now().String())
		return auth.Sign(userID, secret, time.Now(), nonce)
	}
}

func TestBindRoundTripThroughBridge(t *testing.T) {
	server := startBridge(t)

	bind := wsbind.New(transport.DialConfig{
		URL:      wsURL(server, testPath),
		NewToken: signer("alice", testSecret),
	})

	receiveFuncs, _, err := bind.Open(0)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer bind.Close()

	waitConnected(t, bind)

	endpoint, err := bind.ParseEndpoint("ignored")
	if err != nil {
		t.Fatalf("ParseEndpoint() error = %v", err)
	}

	for i := range 100 {
		packet := bytes.Repeat([]byte{byte(i)}, 1000+i)
		if err := bind.Send([][]byte{packet}, endpoint); err != nil {
			t.Fatalf("Send() error = %v", err)
		}

		packets := [][]byte{make([]byte, 65535)}
		sizes := []int{0}
		eps := []conn.Endpoint{nil}

		n, err := receiveFuncs[0](packets, sizes, eps)
		if err != nil || n != 1 {
			t.Fatalf("receive n=%d err=%v", n, err)
		}

		if !bytes.Equal(packets[0][:sizes[0]], packet) {
			t.Fatalf("packet %d mismatch", i)
		}
	}
}

func TestBindCloseUnblocksReceive(t *testing.T) {
	server := startBridge(t)

	bind := wsbind.New(transport.DialConfig{
		URL:      wsURL(server, testPath),
		NewToken: signer("alice", testSecret),
	})

	receiveFuncs, _, err := bind.Open(0)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	waitConnected(t, bind)

	result := make(chan error, 1)
	go func() {
		_, err := receiveFuncs[0]([][]byte{make([]byte, 2000)}, []int{0}, []conn.Endpoint{nil})
		result <- err
	}()

	bind.Close()

	select {
	case err := <-result:
		if !strings.Contains(err.Error(), "closed") {
			t.Fatalf("receive after Close error = %v, want net.ErrClosed", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("receive did not return after Close")
	}

	// wireguard-go 会在 Close 之后再次 Open，必须可以重新打开。
	if _, _, err := bind.Open(0); err != nil {
		t.Fatalf("re-Open() error = %v", err)
	}
	bind.Close()
}

func TestBridgeRejectsBadRequestsWith404(t *testing.T) {
	server := startBridge(t)

	cases := []struct {
		name   string
		path   string
		header string
	}{
		{"wrong path", "/other", auth.Sign("alice", testSecret, time.Now(), [auth.NonceSize]byte{1})},
		{"no token", testPath, ""},
		{"wrong secret", testPath, auth.Sign("alice", []byte("wrong-secret-wrong-secret-wrong!"), time.Now(), [auth.NonceSize]byte{2})},
		{"expired", testPath, auth.Sign("alice", testSecret, time.Now().Add(-time.Hour), [auth.NonceSize]byte{3})},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodGet, server.URL+tc.path, nil)
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", "websocket")
			req.Header.Set("Sec-WebSocket-Version", "13")
			req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
			if tc.header != "" {
				req.Header.Set(auth.TokenHeader, tc.header)
			}

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("request error = %v", err)
			}
			resp.Body.Close()

			if resp.StatusCode != http.StatusNotFound {
				t.Fatalf("status = %d, want 404", resp.StatusCode)
			}
		})
	}
}

func TestBridgeRejectsReplayedToken(t *testing.T) {
	server := startBridge(t)
	token := auth.Sign("alice", testSecret, time.Now(), [auth.NonceSize]byte{9})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	first, err := transport.Dial(ctx, transport.DialConfig{
		URL:      wsURL(server, testPath),
		NewToken: func() string { return token },
	})
	if err != nil {
		t.Fatalf("first Dial() error = %v", err)
	}
	first.Close()

	_, err = transport.Dial(ctx, transport.DialConfig{
		URL:      wsURL(server, testPath),
		NewToken: func() string { return token },
	})
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("replayed Dial() error = %v, want 404", err)
	}
}

func waitConnected(t *testing.T, bind *wsbind.Bind) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for !bind.IsConnected() {
		if time.Now().After(deadline) {
			t.Fatalf("bind not connected: %v", bind.LastError())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestBindQueuesPacketsUntilConnected(t *testing.T) {
	b := &bridge{
		path:          testPath,
		wireGuardAddr: startUDPEcho(t),
		registry:      newSessionRegistry(),
		now:           time.Now,
	}
	b.verifier.Store(auth.NewVerifier(map[string][]byte{"alice": testSecret}, time.Minute))

	// 握手前延迟，保证 Send 一定发生在连通之前。
	slowBridge := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		b.ServeHTTP(w, r)
	})
	server := httptest.NewServer(slowBridge)
	t.Cleanup(server.Close)

	bind := wsbind.New(transport.DialConfig{
		URL:      wsURL(server, testPath),
		NewToken: signer("alice", testSecret),
	})
	receiveFuncs, _, err := bind.Open(0)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer bind.Close()

	packet := []byte("handshake-initiation")
	if err := bind.Send([][]byte{packet}, nil); err != nil {
		t.Fatalf("Send() before connect error = %v", err)
	}

	if bind.IsConnected() {
		t.Fatal("bind connected too early, test cannot exercise the queue")
	}

	packets := [][]byte{make([]byte, 2000)}
	sizes := []int{0}
	n, err := receiveFuncs[0](packets, sizes, []conn.Endpoint{nil})
	if err != nil || n != 1 || !bytes.Equal(packets[0][:sizes[0]], packet) {
		t.Fatalf("queued packet not delivered: n=%d err=%v", n, err)
	}
}

func TestBindDeliversBatchAcrossSmallReceives(t *testing.T) {
	server := startBridge(t)

	bind := wsbind.New(transport.DialConfig{
		URL:      wsURL(server, testPath),
		NewToken: signer("alice", testSecret),
	})
	receiveFuncs, _, err := bind.Open(0)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer bind.Close()
	waitConnected(t, bind)

	const batch = 10
	sent := make([][]byte, batch)
	for i := range sent {
		sent[i] = bytes.Repeat([]byte{byte(i + 1)}, 100+i)
	}
	if err := bind.Send(sent, nil); err != nil {
		t.Fatalf("Send() error = %v", err)
	}

	// 每次只给 3 个缓冲区，剩下的包必须在后续调用中按顺序交付。
	var received [][]byte
	for len(received) < batch {
		packets := [][]byte{make([]byte, 2000), make([]byte, 2000), make([]byte, 2000)}
		sizes := make([]int, len(packets))
		n, err := receiveFuncs[0](packets, sizes, make([]conn.Endpoint, len(packets)))
		if err != nil {
			t.Fatalf("receive error = %v", err)
		}
		for i := range n {
			received = append(received, packets[i][:sizes[i]])
		}
	}

	for i := range sent {
		if !bytes.Equal(received[i], sent[i]) {
			t.Fatalf("packet %d mismatch", i)
		}
	}
}

func TestBridgeCountsTrafficAndKicksRemovedUser(t *testing.T) {
	server, b := startBridgeWithState(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, err := transport.Dial(ctx, transport.DialConfig{
		URL:      wsURL(server, testPath),
		NewToken: signer("alice", testSecret),
	})
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	defer conn.Close()

	const packetCount = 10
	const packetSize = 1000
	packet := bytes.Repeat([]byte{0x42}, packetSize)
	for range packetCount {
		if err := conn.WritePackets([][]byte{packet}); err != nil {
			t.Fatalf("WritePackets() error = %v", err)
		}
	}

	// 回显服务器把包原样发回，收齐后上下行计数都应是 10 * 1000 字节。
	buf := make([]byte, transport.MaxMessageReadSize)
	received := 0
	for received < packetCount*packetSize {
		n, err := conn.ReadMessage(buf)
		if err != nil {
			t.Fatalf("ReadMessage() error = %v", err)
		}
		rest := buf[:n]
		for len(rest) > 0 {
			var got []byte
			got, rest, err = transport.NextRecord(rest)
			if err != nil {
				t.Fatalf("NextRecord() error = %v", err)
			}
			received += len(got)
		}
	}

	stats := b.registry.snapshot()
	if len(stats) != 1 || stats[0].ID != "alice" || len(stats[0].Sessions) != 1 {
		t.Fatalf("snapshot = %+v, want one online session for alice", stats)
	}
	if stats[0].RxBytes != packetCount*packetSize || stats[0].TxBytes != packetCount*packetSize {
		t.Fatalf("rx/tx = %d/%d, want %d", stats[0].RxBytes, stats[0].TxBytes, packetCount*packetSize)
	}

	if kicked := b.registry.kickRemovedUsers(map[string]bool{}); kicked != 1 {
		t.Fatalf("kickRemovedUsers() = %d, want 1", kicked)
	}

	if _, err := conn.ReadMessage(buf); err == nil {
		t.Fatal("ReadMessage() succeeded after kick, want connection closed")
	}
}
