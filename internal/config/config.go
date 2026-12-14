// Package config 定义客户端和服务端的配置结构，配置文件格式为 JSON。
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"strings"
)

const (
	// DefaultMTU 与原版 WireGuard 保持一致；外层走 TCP，不受路径 MTU 限制。
	DefaultMTU = 1420

	// DefaultTokenWindowSeconds 是认证 token 允许的时钟偏差。
	DefaultTokenWindowSeconds = 60

	// DefaultPersistentKeepaliveSeconds 保证服务端在客户端重连后能尽快学到新的回程端点。
	DefaultPersistentKeepaliveSeconds = 25

	minMTU = 1280
	maxMTU = 9000

	wireGuardKeySize = 32

	// minUserSecretSize 对应 128 位强度，低于这个值的 HMAC 密钥视为配置错误。
	minUserSecretSize = 16

	// DefaultWireGuardInterface 与 setup-server.sh 创建的网卡一致。
	DefaultWireGuardInterface = "wg0"

	serverConfigMode = 0o600
)

// userIDPattern 限制用户 ID 的字符集，因为 token 用 "." 分隔各字段。
var userIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// serverNamePattern 限制客户端保存的服务器名：用作文件名，允许域名里的点，但不能以点开头。
var serverNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,63}$`)

// ClientConfig 是客户端完整配置：WireGuard 本端、对端和传输层参数。
type ClientConfig struct {
	Interface InterfaceConfig `json:"interface"`
	Peer      PeerConfig      `json:"peer"`
	Transport TransportConfig `json:"transport"`
}

// InterfaceConfig 对应 wg-quick 的 [Interface] 段。
type InterfaceConfig struct {
	PrivateKey string         `json:"private_key"`
	Addresses  []netip.Prefix `json:"addresses"`
	DNS        []netip.Addr   `json:"dns,omitempty"`
	MTU        int            `json:"mtu,omitempty"`
}

// PeerConfig 对应 wg-quick 的 [Peer] 段；Endpoint 由 TransportConfig.URL 代替。
type PeerConfig struct {
	PublicKey                  string         `json:"public_key"`
	PresharedKey               string         `json:"preshared_key,omitempty"`
	AllowedIPs                 []netip.Prefix `json:"allowed_ips"`
	PersistentKeepaliveSeconds int            `json:"persistent_keepalive_seconds,omitempty"`
}

// TransportConfig 描述客户端如何连到服务端的 WSS 入口。
type TransportConfig struct {
	// URL 形如 wss://vpn.example.com/<secret-path>；ws:// 只用于本地调试。
	URL string `json:"url"`

	// CertPinSHA256 是服务端自签证书 SPKI 的 SHA-256（hex），代替 CA 校验。
	CertPinSHA256 string `json:"cert_pin_sha256"`

	UserID string `json:"user_id"`

	// UserSecret 是 base64 编码的 HMAC 密钥，只用于生成认证 token。
	UserSecret string `json:"user_secret"`
}

// ServerConfig 是服务端桥接进程的配置。
type ServerConfig struct {
	// ListenAddr 只允许回环地址，外部流量一律经 nginx 反代进来。
	ListenAddr string `json:"listen_addr"`

	// Path 是 WebSocket 的秘密路径，与 nginx 的 location 一致，桥接自己也再校验一次。
	Path string `json:"path"`

	// WireGuardAddr 是本机内核 WireGuard 的监听地址，桥接只会转发到这里。
	WireGuardAddr string `json:"wireguard_addr"`

	TokenWindowSeconds int `json:"token_window_seconds,omitempty"`

	// WireGuardInterface 是由 wgt-server 管理 peer 和限速规则的内核 WG 网卡。
	WireGuardInterface string `json:"wireguard_interface,omitempty"`

	// TunnelCIDR 是服务端隧道地址和网段（如 10.66.0.1/24），新用户的地址从这个网段里分配。
	// 旧版配置没有这一项，由 user migrate 从 wg0.conf 补上。
	TunnelCIDR netip.Prefix `json:"tunnel_cidr,omitempty"`

	// DefaultLimitMbps 是没有单独设置限额的用户的带宽上限（上下行各自），0 表示不限。
	DefaultLimitMbps int `json:"default_limit_mbps,omitempty"`

	Users []UserConfig `json:"users"`

	// ClientDefaults 是 add-peer 生成客户端配置时用到的公共参数。
	ClientDefaults ClientDefaults `json:"client_defaults"`
}

// UserConfig 是服务端记录的一个用户：认证密钥、WireGuard peer 参数和限额。
// server.json 是用户的唯一数据来源，wg0 的 peer 由 wgt-server 按它同步。
type UserConfig struct {
	ID     string `json:"id"`
	Secret string `json:"secret"`

	// PublicKey、PresharedKey、Address 在旧版配置里为空，由 user migrate 从 wg0.conf 补上。
	PublicKey    string       `json:"public_key,omitempty"`
	PresharedKey string       `json:"preshared_key,omitempty"`
	Address      netip.Prefix `json:"address,omitempty"`

	// LimitMbps 为 nil 时使用 default_limit_mbps；0 表示这个用户不限速。
	LimitMbps *int `json:"limit_mbps,omitempty"`
}

// EffectiveLimitMbps 返回用户实际生效的限额，0 表示不限。
func (u UserConfig) EffectiveLimitMbps(defaultMbps int) int {
	if u.LimitMbps == nil {
		return defaultMbps
	}

	return *u.LimitMbps
}

// HasPeer 表示这个用户的 WireGuard peer 信息是否完整，旧版未迁移的用户返回 false。
func (u UserConfig) HasPeer() bool {
	return u.PublicKey != "" && u.Address.IsValid()
}

// ClientDefaults 是所有客户端共用的连接参数。
type ClientDefaults struct {
	URL                string         `json:"url"`
	CertPinSHA256      string         `json:"cert_pin_sha256"`
	WireGuardPublicKey string         `json:"wireguard_public_key"`
	AllowedIPs         []netip.Prefix `json:"allowed_ips"`
	DNS                []netip.Addr   `json:"dns,omitempty"`
}

// LoadClient 读取、补默认值并校验客户端配置文件。
func LoadClient(path string) (*ClientConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	return ParseClient(raw)
}

// ParseClient 解析客户端配置内容，供 GUI 导入时先校验再落盘。
func ParseClient(raw []byte) (*ClientConfig, error) {
	var cfg ClientConfig
	if err := decodeStrict(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse client config: %w", err)
	}

	if cfg.Interface.MTU == 0 {
		cfg.Interface.MTU = DefaultMTU
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return &cfg, nil
}

// LoadServer 读取、补默认值并校验服务端配置文件。
func LoadServer(path string) (*ServerConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var cfg ServerConfig
	if err := decodeStrict(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse server config: %w", err)
	}

	if cfg.TokenWindowSeconds == 0 {
		cfg.TokenWindowSeconds = DefaultTokenWindowSeconds
	}

	if cfg.WireGuardInterface == "" {
		cfg.WireGuardInterface = DefaultWireGuardInterface
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return &cfg, nil
}

// SaveServer 校验后原子写回服务端配置（先写临时文件再改名），权限 0600，因为里面有用户密钥。
// 运行中的 wgt-server 随时可能重新加载，不能让它读到写了一半的文件。
func SaveServer(path string, cfg *ServerConfig) error {
	if err := cfg.Validate(); err != nil {
		return err
	}

	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}

	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, append(raw, '\n'), serverConfigMode); err != nil {
		return err
	}

	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return err
	}

	return nil
}

// Validate 检查客户端配置的必填项和取值范围。
func (c *ClientConfig) Validate() error {
	if _, err := DecodeKey(c.Interface.PrivateKey); err != nil {
		return fmt.Errorf("interface.private_key: %w", err)
	}

	if len(c.Interface.Addresses) == 0 {
		return errors.New("interface.addresses: at least one address required")
	}

	if c.Interface.MTU < minMTU || c.Interface.MTU > maxMTU {
		return fmt.Errorf("interface.mtu: must be between %d and %d", minMTU, maxMTU)
	}

	if _, err := DecodeKey(c.Peer.PublicKey); err != nil {
		return fmt.Errorf("peer.public_key: %w", err)
	}

	if c.Peer.PresharedKey != "" {
		if _, err := DecodeKey(c.Peer.PresharedKey); err != nil {
			return fmt.Errorf("peer.preshared_key: %w", err)
		}
	}

	if len(c.Peer.AllowedIPs) == 0 {
		return errors.New("peer.allowed_ips: at least one prefix required")
	}

	if c.Peer.PersistentKeepaliveSeconds < 0 {
		return errors.New("peer.persistent_keepalive_seconds: must not be negative")
	}

	return c.Transport.validate()
}

func (t *TransportConfig) validate() error {
	u, err := url.Parse(t.URL)
	if err != nil {
		return fmt.Errorf("transport.url: %w", err)
	}

	if u.Scheme != "wss" && u.Scheme != "ws" {
		return errors.New("transport.url: scheme must be wss (or ws for local debugging)")
	}

	if u.Hostname() == "" {
		return errors.New("transport.url: host required")
	}

	if u.Scheme == "wss" {
		if _, err := t.CertPin(); err != nil {
			return fmt.Errorf("transport.cert_pin_sha256: %w", err)
		}
	}

	if !userIDPattern.MatchString(t.UserID) {
		return errors.New("transport.user_id: must match [A-Za-z0-9_-]{1,64}")
	}

	if _, err := DecodeUserSecret(t.UserSecret); err != nil {
		return fmt.Errorf("transport.user_secret: %w", err)
	}

	return nil
}

// CertPin 解码证书指纹。
func (t *TransportConfig) CertPin() ([sha256.Size]byte, error) {
	return DecodeCertPin(t.CertPinSHA256)
}

// Validate 检查服务端配置；监听地址和 WG 地址都必须是回环地址。
func (c *ServerConfig) Validate() error {
	listenAddr, err := netip.ParseAddrPort(c.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen_addr: %w", err)
	}

	if !listenAddr.Addr().IsLoopback() {
		return errors.New("listen_addr: must be a loopback address, expose it through nginx")
	}

	if !strings.HasPrefix(c.Path, "/") || len(c.Path) < 2 {
		return errors.New("path: must start with / and not be the root")
	}

	wireGuardAddr, err := netip.ParseAddrPort(c.WireGuardAddr)
	if err != nil {
		return fmt.Errorf("wireguard_addr: %w", err)
	}

	if !wireGuardAddr.Addr().IsLoopback() {
		return errors.New("wireguard_addr: must be a loopback address")
	}

	if c.TokenWindowSeconds <= 0 {
		return errors.New("token_window_seconds: must be positive")
	}

	if c.TunnelCIDR.IsValid() && !c.TunnelCIDR.Addr().Is4() {
		return errors.New("tunnel_cidr: only IPv4 is supported")
	}

	if c.DefaultLimitMbps < 0 {
		return errors.New("default_limit_mbps: must not be negative")
	}

	return c.validateUsers()
}

// validateUsers 检查用户 ID、公钥、地址都不重复，地址必须是隧道网段内的单个主机地址。
func (c *ServerConfig) validateUsers() error {
	seenIDs := make(map[string]bool)
	seenKeys := make(map[string]bool)
	seenAddrs := make(map[netip.Addr]bool)

	for _, user := range c.Users {
		if !userIDPattern.MatchString(user.ID) {
			return fmt.Errorf("users: invalid id %q", user.ID)
		}

		if seenIDs[user.ID] {
			return fmt.Errorf("users: duplicate id %q", user.ID)
		}
		seenIDs[user.ID] = true

		if _, err := DecodeUserSecret(user.Secret); err != nil {
			return fmt.Errorf("users[%s].secret: %w", user.ID, err)
		}

		if err := c.validateUserPeer(user); err != nil {
			return fmt.Errorf("users[%s].%w", user.ID, err)
		}

		if user.PublicKey != "" {
			if seenKeys[user.PublicKey] {
				return fmt.Errorf("users[%s].public_key: used by another user", user.ID)
			}
			seenKeys[user.PublicKey] = true
		}

		if user.Address.IsValid() {
			if seenAddrs[user.Address.Addr()] {
				return fmt.Errorf("users[%s].address: used by another user", user.ID)
			}
			seenAddrs[user.Address.Addr()] = true
		}
	}

	return nil
}

func (c *ServerConfig) validateUserPeer(user UserConfig) error {
	if user.PublicKey != "" {
		if _, err := DecodeKey(user.PublicKey); err != nil {
			return fmt.Errorf("public_key: %w", err)
		}
	}

	if user.PresharedKey != "" {
		if _, err := DecodeKey(user.PresharedKey); err != nil {
			return fmt.Errorf("preshared_key: %w", err)
		}
	}

	if user.LimitMbps != nil && *user.LimitMbps < 0 {
		return errors.New("limit_mbps: must not be negative")
	}

	if !user.Address.IsValid() {
		return nil
	}

	if !user.Address.Addr().Is4() || user.Address.Bits() != 32 {
		return errors.New("address: must be a single IPv4 address (/32)")
	}

	if c.TunnelCIDR.IsValid() {
		if !c.TunnelCIDR.Masked().Contains(user.Address.Addr()) || user.Address.Addr() == c.TunnelCIDR.Addr() {
			return fmt.Errorf("address: must be inside %s and not the server address", c.TunnelCIDR)
		}
	}

	return nil
}

// UserSecrets 返回用户 ID 到 HMAC 密钥的映射，供 auth.Verifier 使用。
func (c *ServerConfig) UserSecrets() (map[string][]byte, error) {
	secrets := make(map[string][]byte, len(c.Users))
	for _, user := range c.Users {
		secret, err := DecodeUserSecret(user.Secret)
		if err != nil {
			return nil, fmt.Errorf("users[%s].secret: %w", user.ID, err)
		}
		secrets[user.ID] = secret
	}

	return secrets, nil
}

// ValidUserID 判断用户 ID 是否合法。
func ValidUserID(id string) bool {
	return userIDPattern.MatchString(id)
}

// ValidServerName 判断客户端保存的服务器名是否合法。
func ValidServerName(name string) bool {
	return serverNamePattern.MatchString(name)
}

// DecodeKey 解码 wg 工具格式（base64）的 32 字节密钥。
func DecodeKey(encoded string) ([wireGuardKeySize]byte, error) {
	var key [wireGuardKeySize]byte

	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return key, errors.New("invalid base64")
	}

	if len(raw) != wireGuardKeySize {
		return key, fmt.Errorf("must be %d bytes", wireGuardKeySize)
	}

	copy(key[:], raw)
	return key, nil
}

// DecodeUserSecret 解码 base64 编码的用户认证密钥。
func DecodeUserSecret(encoded string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, errors.New("invalid base64")
	}

	if len(raw) < minUserSecretSize {
		return nil, fmt.Errorf("must be at least %d bytes", minUserSecretSize)
	}

	return raw, nil
}

// DecodeCertPin 解码 hex 编码的 SHA-256 指纹，允许 openssl 输出的冒号分隔格式。
func DecodeCertPin(encoded string) ([sha256.Size]byte, error) {
	var pin [sha256.Size]byte

	cleaned := strings.ReplaceAll(encoded, ":", "")
	raw, err := hex.DecodeString(cleaned)
	if err != nil {
		return pin, errors.New("invalid hex")
	}

	if len(raw) != sha256.Size {
		return pin, fmt.Errorf("must be %d bytes", sha256.Size)
	}

	copy(pin[:], raw)
	return pin, nil
}

// decodeStrict 拒绝未知字段，避免拼错的配置项被静默忽略。
func decodeStrict(raw []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}
