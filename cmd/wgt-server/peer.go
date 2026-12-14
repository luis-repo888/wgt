package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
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

// addPeer 为新用户生成 WG 密钥对、PresharedKey 和认证密钥，写入服务端配置，
// 输出客户端配置文件，并打印需要追加到内核 WireGuard 的 [Peer] 段。
func addPeer(args []string) error {
	flags := flag.NewFlagSet("add-peer", flag.ContinueOnError)
	configPath := flags.String("config", defaultConfigPath, "server config file")
	address := flags.String("address", "", "client tunnel address, e.g. 10.66.0.2/32")
	outPath := flags.String("out", "", "client config output file (default: <user-id>.json)")
	if err := flags.Parse(args); err != nil {
		return err
	}

	if flags.NArg() != 1 {
		return errUsage
	}
	userID := flags.Arg(0)

	if !config.ValidUserID(userID) {
		return fmt.Errorf("invalid user id %q", userID)
	}

	clientAddress, err := netip.ParsePrefix(*address)
	if err != nil {
		return fmt.Errorf("-address: %w", err)
	}

	serverConfig, err := config.LoadServer(*configPath)
	if err != nil {
		return err
	}

	for _, user := range serverConfig.Users {
		if user.ID == userID {
			return fmt.Errorf("user %q already exists", userID)
		}
	}

	keys, err := generatePeerKeys()
	if err != nil {
		return err
	}

	clientConfig := buildClientConfig(serverConfig.ClientDefaults, userID, clientAddress, keys)
	if err := clientConfig.Validate(); err != nil {
		return fmt.Errorf("generated client config is invalid, check client_defaults: %w", err)
	}

	if *outPath == "" {
		*outPath = userID + ".json"
	}

	// 先写客户端配置再改服务端配置：如果写客户端失败，服务端不会多出一个无人持有密钥的用户。
	if err := writeClientConfig(*outPath, clientConfig); err != nil {
		return err
	}

	serverConfig.Users = append(serverConfig.Users, config.UserConfig{ID: userID, Secret: keys.userSecret})
	if err := config.SaveServer(*configPath, serverConfig); err != nil {
		return err
	}

	fmt.Printf("client config written to %s (contains private keys, send it securely)\n\n", *outPath)
	fmt.Printf("append to /etc/wireguard/<iface>.conf:\n\n")
	fmt.Printf("[Peer]\n# %s\nPublicKey = %s\nPresharedKey = %s\nAllowedIPs = %s\n\n",
		userID, keys.publicKey, keys.presharedKey, clientAddress.Masked())
	fmt.Printf("then apply without dropping existing peers:\n\n")
	fmt.Printf("  wg syncconf <iface> <(wg-quick strip <iface>)\n")
	fmt.Printf("  systemctl reload wgt-server\n")

	return nil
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
