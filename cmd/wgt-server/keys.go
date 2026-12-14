package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/netip"
	"os"

	"golang.org/x/crypto/curve25519"

	"wgt/internal/config"
)

const (
	userSecretSize = 32
	keySize        = 32
)

// peerKeys 是为新用户生成的全部密钥，均为 base64 编码。
type peerKeys struct {
	privateKey   string
	publicKey    string
	presharedKey string
	userSecret   string
}

func generatePeerKeys() (peerKeys, error) {
	var privateKey [keySize]byte
	if _, err := rand.Read(privateKey[:]); err != nil {
		return peerKeys{}, err
	}

	// Curve25519 私钥钳位，与 wg genkey 一致。
	privateKey[0] &= 248
	privateKey[31] = (privateKey[31] & 127) | 64

	publicKey, err := curve25519.X25519(privateKey[:], curve25519.Basepoint)
	if err != nil {
		return peerKeys{}, err
	}

	presharedKey := make([]byte, keySize)
	if _, err := rand.Read(presharedKey); err != nil {
		return peerKeys{}, err
	}

	userSecret := make([]byte, userSecretSize)
	if _, err := rand.Read(userSecret); err != nil {
		return peerKeys{}, err
	}

	return peerKeys{
		privateKey:   base64.StdEncoding.EncodeToString(privateKey[:]),
		publicKey:    base64.StdEncoding.EncodeToString(publicKey),
		presharedKey: base64.StdEncoding.EncodeToString(presharedKey),
		userSecret:   base64.StdEncoding.EncodeToString(userSecret),
	}, nil
}

func buildClientConfig(defaults config.ClientDefaults, userID string, address netip.Prefix, keys peerKeys) *config.ClientConfig {
	return &config.ClientConfig{
		Interface: config.InterfaceConfig{
			PrivateKey: keys.privateKey,
			Addresses:  []netip.Prefix{address},
			DNS:        defaults.DNS,
			MTU:        config.DefaultMTU,
		},
		Peer: config.PeerConfig{
			PublicKey:                  defaults.WireGuardPublicKey,
			PresharedKey:               keys.presharedKey,
			AllowedIPs:                 defaults.AllowedIPs,
			PersistentKeepaliveSeconds: config.DefaultPersistentKeepaliveSeconds,
		},
		Transport: config.TransportConfig{
			URL:           defaults.URL,
			CertPinSHA256: defaults.CertPinSHA256,
			UserID:        userID,
			UserSecret:    keys.userSecret,
		},
	}
}

func writeClientConfig(path string, cfg *config.ClientConfig) error {
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}

	// O_EXCL：不覆盖已有文件，避免误删别人的配置。
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()

	if _, err := file.Write(append(raw, '\n')); err != nil {
		return err
	}

	return file.Close()
}
