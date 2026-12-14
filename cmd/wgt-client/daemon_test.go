package main

import (
	"net/netip"
	"net/url"
	"path/filepath"
	"testing"
	"time"
)

func TestParseDeviceStats(t *testing.T) {
	uapi := "private_key=abc\npublic_key=def\nrx_bytes=1500\ntx_bytes=2500\nlast_handshake_time_sec=1800000000\nlast_handshake_time_nsec=5\n\n"

	stats := parseDeviceStats(uapi)

	if stats.rxBytes != 1500 || stats.txBytes != 2500 {
		t.Fatalf("bytes = %d/%d", stats.rxBytes, stats.txBytes)
	}

	if !stats.lastHandshake.Equal(time.Unix(1_800_000_000, 5)) {
		t.Fatalf("lastHandshake = %v", stats.lastHandshake)
	}
}

func TestParseDeviceStatsWithoutHandshake(t *testing.T) {
	stats := parseDeviceStats("rx_bytes=0\nlast_handshake_time_sec=0\nlast_handshake_time_nsec=0\n")

	if !stats.lastHandshake.IsZero() {
		t.Fatalf("lastHandshake = %v, want zero", stats.lastHandshake)
	}
}

func TestPickAddrPrefersIPv4(t *testing.T) {
	addrs := []netip.Addr{
		netip.MustParseAddr("2001:db8::1"),
		netip.MustParseAddr("::ffff:203.0.113.10"),
	}

	got, err := pickAddr(addrs)
	if err != nil {
		t.Fatalf("pickAddr() error = %v", err)
	}

	if got != netip.MustParseAddr("203.0.113.10") {
		t.Fatalf("pickAddr() = %v", got)
	}
}

func TestURLPort(t *testing.T) {
	cases := map[string]uint16{
		"wss://vpn.example.com/ws":      443,
		"ws://vpn.example.com/ws":       80,
		"wss://vpn.example.com:8443/ws": 8443,
	}

	for raw, want := range cases {
		target, _ := url.Parse(raw)
		got, err := urlPort(target)
		if err != nil || got != want {
			t.Errorf("urlPort(%s) = %d, %v; want %d", raw, got, err, want)
		}
	}
}

func TestStatusReportsVersionWithoutConfig(t *testing.T) {
	d := newDaemon(filepath.Join(t.TempDir(), "client.json"))

	status := d.status()

	if status.Version != version {
		t.Errorf("Version = %q, want %q", status.Version, version)
	}

	if status.HasConfig {
		t.Error("HasConfig = true for a missing config file")
	}
}
