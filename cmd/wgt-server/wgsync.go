package main

import (
	"bytes"
	"net"
	"sort"

	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"wgt/internal/config"
)

// syncWireGuard 按 server.json 只增删有变化的 peer，不打断其他用户的会话。
// 还有用户没迁移（缺 peer 信息）时只增改不删除，避免把旧方式配置的 peer 删掉。
func syncWireGuard(cfg *config.ServerConfig) error {
	client, err := wgctrl.New()
	if err != nil {
		return err
	}
	defer client.Close()

	device, err := client.Device(cfg.WireGuardInterface)
	if err != nil {
		return err
	}

	changes, err := diffPeers(device.Peers, cfg.Users, allUsersHavePeers(cfg.Users))
	if err != nil {
		return err
	}

	if len(changes) == 0 {
		return nil
	}

	return client.ConfigureDevice(cfg.WireGuardInterface, wgtypes.Config{Peers: changes})
}

// diffPeers 计算让设备上的 peer 与配置一致所需的最小变更：先删除多余的，再新增或更新不一致的。
func diffPeers(current []wgtypes.Peer, users []config.UserConfig, allowRemove bool) ([]wgtypes.PeerConfig, error) {
	desired := make(map[wgtypes.Key]wgtypes.PeerConfig)
	for _, user := range users {
		if !user.HasPeer() {
			continue
		}

		peerConfig, err := userPeerConfig(user)
		if err != nil {
			return nil, err
		}
		desired[peerConfig.PublicKey] = peerConfig
	}

	var removals []wgtypes.PeerConfig
	existing := make(map[wgtypes.Key]wgtypes.Peer)
	for _, peer := range current {
		existing[peer.PublicKey] = peer
		if _, wanted := desired[peer.PublicKey]; !wanted && allowRemove {
			removals = append(removals, wgtypes.PeerConfig{PublicKey: peer.PublicKey, Remove: true})
		}
	}

	var updates []wgtypes.PeerConfig
	for key, peerConfig := range desired {
		peer, found := existing[key]
		if found && peerMatches(peer, peerConfig) {
			continue
		}
		updates = append(updates, peerConfig)
	}

	sortPeerConfigs(removals)
	sortPeerConfigs(updates)
	return append(removals, updates...), nil
}

func userPeerConfig(user config.UserConfig) (wgtypes.PeerConfig, error) {
	publicKey, err := wgtypes.ParseKey(user.PublicKey)
	if err != nil {
		return wgtypes.PeerConfig{}, err
	}

	var presharedKey wgtypes.Key
	if user.PresharedKey != "" {
		presharedKey, err = wgtypes.ParseKey(user.PresharedKey)
		if err != nil {
			return wgtypes.PeerConfig{}, err
		}
	}

	allowedIP := net.IPNet{
		IP:   user.Address.Addr().AsSlice(),
		Mask: net.CIDRMask(user.Address.Bits(), user.Address.Addr().BitLen()),
	}

	return wgtypes.PeerConfig{
		PublicKey:         publicKey,
		PresharedKey:      &presharedKey,
		ReplaceAllowedIPs: true,
		AllowedIPs:        []net.IPNet{allowedIP},
	}, nil
}

// peerMatches 判断设备上的 peer 是否已经和期望配置一致。
func peerMatches(peer wgtypes.Peer, want wgtypes.PeerConfig) bool {
	if peer.PresharedKey != *want.PresharedKey {
		return false
	}

	if len(peer.AllowedIPs) != len(want.AllowedIPs) {
		return false
	}

	for i, allowed := range peer.AllowedIPs {
		if !allowed.IP.Equal(want.AllowedIPs[i].IP) || !bytes.Equal(allowed.Mask, want.AllowedIPs[i].Mask) {
			return false
		}
	}

	return true
}

func sortPeerConfigs(configs []wgtypes.PeerConfig) {
	sort.Slice(configs, func(i, j int) bool {
		return bytes.Compare(configs[i].PublicKey[:], configs[j].PublicKey[:]) < 0
	})
}
