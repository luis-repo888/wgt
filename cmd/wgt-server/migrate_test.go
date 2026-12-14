package main

import (
	"net/netip"
	"strings"
	"testing"

	"wgt/internal/config"
)

const legacyWGConf = `[Interface]
Address = 10.66.0.1/24
ListenPort = 51820
PrivateKey = cHJpdmF0ZWtleXByaXZhdGVrZXlwcml2YXRla2V5MDA=
PostUp = iptables -A FORWARD -i %i -j ACCEPT

[Peer]
# mac
PublicKey = dGVzdC1wZWVyLXB1YmxpYy1rZXktMDAwMDAwMDAwMDA=
PresharedKey = dGVzdC1wZWVyLXByZXNoYXJlZC1rZXktMDAwMDAwMDA=
AllowedIPs = 10.66.0.2/32
`

func TestParseWGConf(t *testing.T) {
	conf, err := parseWGConf(legacyWGConf)
	if err != nil {
		t.Fatalf("parseWGConf() error = %v", err)
	}

	if conf.Address != netip.MustParsePrefix("10.66.0.1/24") {
		t.Fatalf("Address = %s", conf.Address)
	}

	if len(conf.Peers) != 1 {
		t.Fatalf("got %d peers, want 1", len(conf.Peers))
	}

	peer := conf.Peers[0]
	if peer.Name != "mac" || peer.PublicKey != "dGVzdC1wZWVyLXB1YmxpYy1rZXktMDAwMDAwMDAwMDA=" ||
		peer.PresharedKey != "dGVzdC1wZWVyLXByZXNoYXJlZC1rZXktMDAwMDAwMDA=" ||
		peer.AllowedIP != netip.MustParsePrefix("10.66.0.2/32") {
		t.Fatalf("peer = %+v", peer)
	}

	if strings.Contains(conf.InterfaceOnly, "[Peer]") || !strings.Contains(conf.InterfaceOnly, "PostUp") {
		t.Fatalf("InterfaceOnly should keep [Interface] and drop [Peer]:\n%s", conf.InterfaceOnly)
	}
}

func TestParseWGConfRejectsMultipleAllowedIPs(t *testing.T) {
	content := "[Peer]\nPublicKey = abc\nAllowedIPs = 10.66.0.2/32, 10.0.0.0/8\n"

	if _, err := parseWGConf(content); err == nil {
		t.Fatal("parseWGConf() accepted a peer with multiple AllowedIPs")
	}
}

func TestMergeWGConfPeersFillsUsersAndTunnel(t *testing.T) {
	conf, err := parseWGConf(legacyWGConf)
	if err != nil {
		t.Fatalf("parseWGConf() error = %v", err)
	}
	cfg := &config.ServerConfig{Users: []config.UserConfig{{ID: "mac"}}}

	migrated, err := mergeWGConfPeers(cfg, conf)
	if err != nil {
		t.Fatalf("mergeWGConfPeers() error = %v", err)
	}

	if migrated != 1 || !cfg.Users[0].HasPeer() || cfg.TunnelCIDR != netip.MustParsePrefix("10.66.0.1/24") {
		t.Fatalf("migrated = %d, cfg = %+v", migrated, cfg)
	}
}

func TestMergeWGConfPeersRejectsUnknownPeer(t *testing.T) {
	conf, err := parseWGConf(legacyWGConf)
	if err != nil {
		t.Fatalf("parseWGConf() error = %v", err)
	}
	cfg := &config.ServerConfig{Users: []config.UserConfig{{ID: "someone-else"}}}

	// 继续迁移的话，同步会删掉这个对应不上用户的 peer，所以必须报错。
	if _, err := mergeWGConfPeers(cfg, conf); err == nil {
		t.Fatal("mergeWGConfPeers() accepted a peer without a matching user")
	}
}
