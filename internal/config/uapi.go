package config

import (
	"encoding/hex"
	"fmt"
	"strings"
)

// UAPIEndpoint 是写给 wireguard-go 的占位 Endpoint；wsbind 会忽略它，
// 但 wireguard-go 只有在 peer 有 endpoint 时才会主动发起握手。
const UAPIEndpoint = "wss-server"

// UAPI 生成 wireguard-go IpcSet 所需的配置文本（密钥为 hex 编码）。
func (c *ClientConfig) UAPI() (string, error) {
	privateKey, err := DecodeKey(c.Interface.PrivateKey)
	if err != nil {
		return "", fmt.Errorf("interface.private_key: %w", err)
	}

	publicKey, err := DecodeKey(c.Peer.PublicKey)
	if err != nil {
		return "", fmt.Errorf("peer.public_key: %w", err)
	}

	var builder strings.Builder
	fmt.Fprintf(&builder, "private_key=%s\n", hex.EncodeToString(privateKey[:]))
	builder.WriteString("replace_peers=true\n")
	fmt.Fprintf(&builder, "public_key=%s\n", hex.EncodeToString(publicKey[:]))

	if c.Peer.PresharedKey != "" {
		presharedKey, err := DecodeKey(c.Peer.PresharedKey)
		if err != nil {
			return "", fmt.Errorf("peer.preshared_key: %w", err)
		}
		fmt.Fprintf(&builder, "preshared_key=%s\n", hex.EncodeToString(presharedKey[:]))
	}

	fmt.Fprintf(&builder, "endpoint=%s\n", UAPIEndpoint)
	fmt.Fprintf(&builder, "persistent_keepalive_interval=%d\n", c.Peer.PersistentKeepaliveSeconds)

	builder.WriteString("replace_allowed_ips=true\n")
	for _, prefix := range c.Peer.AllowedIPs {
		fmt.Fprintf(&builder, "allowed_ip=%s\n", prefix.Masked())
	}

	return builder.String(), nil
}
