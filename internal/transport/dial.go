package transport

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"

	"github.com/coder/websocket"
	utls "github.com/refraction-networking/utls"

	"wgt/internal/auth"
)

const (
	// alpnHTTP11 是 WebSocket 握手需要的 ALPN；Chrome 为 WebSocket 单独建连时也只带 http/1.1。
	alpnHTTP11 = "http/1.1"

	// chromeUserAgent 与 uTLS 模拟的 Chrome 版本一致，只出现在 TLS 内部，用于 nginx 日志看起来正常。
	chromeUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/133.0.0.0 Safari/537.36"
)

var ErrCertPinMismatch = errors.New("server certificate pin mismatch")

// DialConfig 是客户端拨号参数。
type DialConfig struct {
	// URL 形如 wss://vpn.example.com/<secret-path>；ws:// 只用于本地调试。
	URL string

	// CertPin 是服务端证书 SPKI 的 SHA-256；自签证书不走 CA 校验，只认这个指纹。
	CertPin [sha256.Size]byte

	// ServerAddr 不为零时，TCP 直接连到这个地址（SNI 和 Host 仍用 URL 里的域名），
	// 保证实际连接的 IP 就是加了排除路由的那个，避免 DNS 变化导致流量绕进隧道。
	ServerAddr netip.AddrPort

	// NewToken 每次拨号都重新生成 Authorization 头，因为服务端会拒绝重放的 token。
	NewToken func() string
}

// Dial 用 uTLS（Chrome 指纹）建立 TLS 连接，校验证书指纹后完成 WebSocket 握手。
func Dial(ctx context.Context, cfg DialConfig) (*PacketConn, error) {
	target, err := url.Parse(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("parse url: %w", err)
	}

	transport := &http.Transport{
		// 每条 WebSocket 都是独立的长连接，不需要连接池，也不走系统代理。
		DisableKeepAlives: true,
		Proxy:             nil,
		DialContext: func(ctx context.Context, network string, addr string) (net.Conn, error) {
			return dialTCP(ctx, cfg.ServerAddr, addr)
		},
		DialTLSContext: func(ctx context.Context, network string, addr string) (net.Conn, error) {
			return dialTLS(ctx, addr, target.Hostname(), cfg)
		},
	}

	header := http.Header{}
	header.Set("User-Agent", chromeUserAgent)
	if cfg.NewToken != nil {
		header.Set(auth.TokenHeader, cfg.NewToken())
	}

	ws, resp, err := websocket.Dial(ctx, cfg.URL, &websocket.DialOptions{
		HTTPClient:      &http.Client{Transport: transport},
		HTTPHeader:      header,
		CompressionMode: websocket.CompressionDisabled,
	})
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("websocket handshake rejected with status %d: %w", resp.StatusCode, err)
		}
		return nil, err
	}

	return NewPacketConn(ws), nil
}

// dialTCP 连接 addr；设置了 serverAddr 时用它代替 DNS 解析结果。
func dialTCP(ctx context.Context, serverAddr netip.AddrPort, addr string) (net.Conn, error) {
	if serverAddr.IsValid() {
		addr = serverAddr.String()
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}

	// WireGuard 包本身就是完整的数据单元，不需要 Nagle 合并。Go 默认已开启 NoDelay，这里显式声明意图。
	if tcpConn, ok := conn.(*net.TCPConn); ok {
		_ = tcpConn.SetNoDelay(true)
	}

	return conn, nil
}

// dialTLS 建立 TCP 连接并用 uTLS 完成握手。
func dialTLS(ctx context.Context, addr string, serverName string, cfg DialConfig) (net.Conn, error) {
	tcpConn, err := dialTCP(ctx, cfg.ServerAddr, addr)
	if err != nil {
		return nil, err
	}

	tlsConfig := &utls.Config{
		ServerName: serverName,
		// 自签证书无法通过 CA 校验，改由 VerifyPeerCertificate 做指纹校验。
		InsecureSkipVerify: true,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
			return verifyPin(rawCerts, cfg.CertPin)
		},
	}

	spec, err := chromeHTTP11Spec()
	if err != nil {
		tcpConn.Close()
		return nil, err
	}

	tlsConn := utls.UClient(tcpConn, tlsConfig, utls.HelloCustom)
	if err := tlsConn.ApplyPreset(&spec); err != nil {
		tcpConn.Close()
		return nil, fmt.Errorf("apply tls preset: %w", err)
	}

	if err := tlsConn.HandshakeContext(ctx); err != nil {
		tcpConn.Close()
		return nil, fmt.Errorf("tls handshake: %w", err)
	}

	return tlsConn, nil
}

// chromeHTTP11Spec 取 uTLS 内置的 Chrome ClientHello，只把 ALPN 改为 http/1.1。
// 如果保留 h2，nginx 会协商成 HTTP/2，WebSocket 的 HTTP/1.1 升级就会失败。
func chromeHTTP11Spec() (utls.ClientHelloSpec, error) {
	spec, err := utls.UTLSIdToSpec(utls.HelloChrome_Auto)
	if err != nil {
		return spec, fmt.Errorf("load chrome tls spec: %w", err)
	}

	for _, extension := range spec.Extensions {
		alpn, ok := extension.(*utls.ALPNExtension)
		if ok {
			alpn.AlpnProtocols = []string{alpnHTTP11}
		}
	}

	return spec, nil
}

// verifyPin 检查服务端叶子证书的 SPKI 指纹是否与 pin 一致。
func verifyPin(rawCerts [][]byte, pin [sha256.Size]byte) error {
	if len(rawCerts) == 0 {
		return ErrCertPinMismatch
	}

	leaf, err := x509.ParseCertificate(rawCerts[0])
	if err != nil {
		return fmt.Errorf("parse server certificate: %w", err)
	}

	actual := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	if subtle.ConstantTimeCompare(actual[:], pin[:]) != 1 {
		return ErrCertPinMismatch
	}

	return nil
}

// SPKIPin 计算 DER 证书的 SPKI SHA-256，供工具和测试生成 pin。
func SPKIPin(certDER []byte) ([sha256.Size]byte, error) {
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		return [sha256.Size]byte{}, err
	}

	return sha256.Sum256(cert.RawSubjectPublicKeyInfo), nil
}
