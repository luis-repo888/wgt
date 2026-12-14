package transport

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestNextBackoff(t *testing.T) {
	cases := map[int]time.Duration{
		0:  1 * time.Second,
		1:  2 * time.Second,
		4:  16 * time.Second,
		5:  maxBackoff,
		50: maxBackoff,
	}

	for attempt, want := range cases {
		if got := NextBackoff(attempt); got != want {
			t.Errorf("NextBackoff(%d) = %v, want %v", attempt, got, want)
		}
	}
}

func TestReadFull(t *testing.T) {
	buf := make([]byte, 4)

	n, err := readFull(bytes.NewReader([]byte("abcd")), buf)
	if err != nil || n != 4 {
		t.Fatalf("exact fit: n=%d err=%v", n, err)
	}

	n, err = readFull(bytes.NewReader([]byte("ab")), buf)
	if err != nil || n != 2 {
		t.Fatalf("short message: n=%d err=%v", n, err)
	}

	_, err = readFull(bytes.NewReader([]byte("abcde")), buf)
	if !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("oversized message: err=%v, want ErrMessageTooLarge", err)
	}
}

// newEchoTLSServer 启动一个自签证书的 WSS 回显服务，并返回它的证书指纹和收到的 Authorization 头。
func newEchoTLSServer(t *testing.T) (*httptest.Server, [32]byte, chan string) {
	t.Helper()

	authHeaders := make(chan string, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeaders <- r.Header.Get("Authorization")

		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn := NewPacketConn(ws)
		defer conn.Close()

		// 原样回显整条消息：先拆出所有包，再整批写回。
		buf := make([]byte, MaxMessageReadSize)
		for {
			n, err := conn.ReadMessage(buf)
			if err != nil {
				return
			}

			var packets [][]byte
			rest := buf[:n]
			for len(rest) > 0 {
				var packet []byte
				packet, rest, err = NextRecord(rest)
				if err != nil {
					return
				}
				packets = append(packets, packet)
			}

			if err := conn.WritePackets(packets); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)

	pin, err := SPKIPin(server.Certificate().Raw)
	if err != nil {
		t.Fatalf("SPKIPin() error = %v", err)
	}

	return server, pin, authHeaders
}

func wssURL(server *httptest.Server) string {
	return strings.Replace(server.URL, "https://", "wss://", 1) + "/ws"
}

func TestDialWithMatchingPin(t *testing.T) {
	server, pin, authHeaders := newEchoTLSServer(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	conn, err := Dial(ctx, DialConfig{
		URL:      wssURL(server),
		CertPin:  pin,
		NewToken: func() string { return "Bearer test-token" },
	})
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	defer conn.Close()

	if got := <-authHeaders; got != "Bearer test-token" {
		t.Fatalf("server got Authorization %q", got)
	}

	packet := bytes.Repeat([]byte{0xab}, 1420)
	if err := conn.WritePackets([][]byte{packet}); err != nil {
		t.Fatalf("WritePackets() error = %v", err)
	}

	buf := make([]byte, MaxMessageReadSize)
	n, err := conn.ReadMessage(buf)
	if err != nil {
		t.Fatalf("ReadMessage() error = %v", err)
	}

	got, rest, err := NextRecord(buf[:n])
	if err != nil || len(rest) != 0 || !bytes.Equal(got, packet) {
		t.Fatalf("echo mismatch: got %d bytes, rest %d, err %v", len(got), len(rest), err)
	}
}

func TestDialRejectsWrongPin(t *testing.T) {
	server, pin, _ := newEchoTLSServer(t)
	pin[0] ^= 0xff

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, err := Dial(ctx, DialConfig{URL: wssURL(server), CertPin: pin})
	if !errors.Is(err, ErrCertPinMismatch) {
		t.Fatalf("Dial() error = %v, want ErrCertPinMismatch", err)
	}
}

func TestDialUsesServerAddrOverride(t *testing.T) {
	server, pin, _ := newEchoTLSServer(t)
	serverAddr := netip.MustParseAddrPort(strings.TrimPrefix(server.URL, "https://"))

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// 域名无法解析，只有使用 ServerAddr 才能连上，同时 SNI 仍是域名。
	conn, err := Dial(ctx, DialConfig{
		URL:        "wss://vpn.invalid/ws",
		CertPin:    pin,
		ServerAddr: serverAddr,
	})
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	conn.Close()
}

func TestDialRejectsServerChoosingHTTP2(t *testing.T) {
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)

	pin, err := SPKIPin(server.Certificate().Raw)
	if err != nil {
		t.Fatalf("SPKIPin() error = %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, err = Dial(ctx, DialConfig{URL: wssURL(server), CertPin: pin})
	if !errors.Is(err, ErrServerNegotiatedHTTP2) {
		t.Fatalf("Dial() error = %v, want ErrServerNegotiatedHTTP2", err)
	}
}
