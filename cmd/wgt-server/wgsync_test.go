package main

import (
	"net"
	"net/netip"
	"testing"

	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"

	"wgt/internal/config"
)

func mustKey(t *testing.T) wgtypes.Key {
	t.Helper()

	key, err := wgtypes.GeneratePrivateKey()
	if err != nil {
		t.Fatalf("GeneratePrivateKey() error = %v", err)
	}
	return key.PublicKey()
}

func testUser(id string, key wgtypes.Key, psk wgtypes.Key, address string) config.UserConfig {
	return config.UserConfig{
		ID:           id,
		PublicKey:    key.String(),
		PresharedKey: psk.String(),
		Address:      netip.MustParsePrefix(address),
	}
}

func devicePeer(key wgtypes.Key, psk wgtypes.Key, address string) wgtypes.Peer {
	_, ipNet, _ := net.ParseCIDR(address)
	return wgtypes.Peer{PublicKey: key, PresharedKey: psk, AllowedIPs: []net.IPNet{*ipNet}}
}

func TestDiffPeersAddsRemovesAndKeeps(t *testing.T) {
	keep, add, stale := mustKey(t), mustKey(t), mustKey(t)
	psk := mustKey(t)

	current := []wgtypes.Peer{
		devicePeer(keep, psk, "10.66.0.2/32"),
		devicePeer(stale, psk, "10.66.0.9/32"),
	}
	users := []config.UserConfig{
		testUser("keep", keep, psk, "10.66.0.2/32"),
		testUser("add", add, psk, "10.66.0.3/32"),
	}

	changes, err := diffPeers(current, users, true)
	if err != nil {
		t.Fatalf("diffPeers() error = %v", err)
	}

	if len(changes) != 2 {
		t.Fatalf("got %d changes, want 2 (remove stale, add new): %+v", len(changes), changes)
	}

	if changes[0].PublicKey != stale || !changes[0].Remove {
		t.Fatalf("first change should remove the stale peer: %+v", changes[0])
	}

	if changes[1].PublicKey != add || changes[1].Remove || !changes[1].ReplaceAllowedIPs {
		t.Fatalf("second change should add the new peer: %+v", changes[1])
	}
}

func TestDiffPeersUpdatesChangedAddress(t *testing.T) {
	key, psk := mustKey(t), mustKey(t)
	current := []wgtypes.Peer{devicePeer(key, psk, "10.66.0.2/32")}
	users := []config.UserConfig{testUser("alice", key, psk, "10.66.0.5/32")}

	changes, err := diffPeers(current, users, true)
	if err != nil {
		t.Fatalf("diffPeers() error = %v", err)
	}

	if len(changes) != 1 || changes[0].AllowedIPs[0].String() != "10.66.0.5/32" {
		t.Fatalf("changes = %+v, want one update to 10.66.0.5/32", changes)
	}
}

func TestDiffPeersKeepsUnknownPeersBeforeMigration(t *testing.T) {
	legacy := mustKey(t)
	current := []wgtypes.Peer{devicePeer(legacy, mustKey(t), "10.66.0.2/32")}
	users := []config.UserConfig{{ID: "not-migrated"}}

	changes, err := diffPeers(current, users, false)
	if err != nil {
		t.Fatalf("diffPeers() error = %v", err)
	}

	if len(changes) != 0 {
		t.Fatalf("changes = %+v, want none while users are not migrated", changes)
	}
}
