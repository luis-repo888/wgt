package main

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/tuntest"

	"wgt/internal/ipc"
	"wgt/internal/transport"
	"wgt/internal/wsbind"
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
	d := newDaemon(t.TempDir())

	status := d.status()

	if status.Version != version {
		t.Errorf("Version = %q, want %q", status.Version, version)
	}

	if status.HasConfig {
		t.Error("HasConfig = true for a missing config file")
	}
}

// 手动连接失败后 watchdog 还在重试：状态必须是 connecting 并指向正在重试的服务器，界面才会给出“断开”。
func TestStatusReportsPendingRetryAsConnecting(t *testing.T) {
	d := newDaemon(t.TempDir())

	for _, host := range []string{"sg.example.com", "jp.example.com"} {
		if _, err := d.store.save("", testClientConfig(host)); err != nil {
			t.Fatal(err)
		}
	}

	if err := d.store.setLastServer("sg.example.com"); err != nil {
		t.Fatal(err)
	}

	d.wantConnected = true
	d.wantServer = "jp.example.com"
	d.lastErr = errors.New("resolve jp.example.com: no such host")

	status := d.status()

	if status.State != ipc.StateConnecting {
		t.Errorf("State = %q, want %q", status.State, ipc.StateConnecting)
	}

	if status.Server != "jp.example.com" {
		t.Errorf("Server = %q, want the server being retried", status.Server)
	}

	if status.Error != d.lastErr.Error() {
		t.Errorf("Error = %q, want %q", status.Error, d.lastErr)
	}

	d.disconnect()

	status = d.status()
	if status.State != ipc.StateDisconnected || status.Server != "sg.example.com" {
		t.Errorf("after disconnect: State = %q, Server = %q", status.State, status.Server)
	}
}

// 网络切换后排除路由已被系统清掉，还原会报错；隧道其实已经断开，不应该把这个错误报给用户。
func TestDisconnectIgnoresRestoreErrors(t *testing.T) {
	d := newDaemon(t.TempDir())

	bind := wsbind.New(transport.DialConfig{})
	logger := device.NewLogger(device.LogLevelSilent, "")
	d.wantConnected = true
	d.tunnel = &tunnel{
		device:     device.NewDevice(tuntest.NewChannelTUN().TUN(), bind, logger),
		bind:       bind,
		restoreNet: func() error { return errors.New("route not in table") },
		server:     "sg",
	}

	resp := d.handle(context.Background(), ipc.Request{Command: ipc.CommandDisconnect})
	if resp.Error != "" || resp.Status.State != ipc.StateDisconnected {
		t.Fatalf("disconnect response: Error = %q, State = %q", resp.Error, resp.Status.State)
	}

	if d.tunnel != nil || d.wantConnected {
		t.Errorf("after disconnect: tunnel = %v, wantConnected = %v", d.tunnel, d.wantConnected)
	}
}
