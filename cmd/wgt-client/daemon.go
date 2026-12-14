package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun"

	"wgt/internal/auth"
	"wgt/internal/config"
	"wgt/internal/ipc"
	"wgt/internal/netcfg"
	"wgt/internal/transport"
	"wgt/internal/wsbind"
)

const (
	resolveTimeout = 10 * time.Second

	// handshakeFreshness 对应 WireGuard 的 REJECT_AFTER_TIME：超过这个时间没有握手，会话已失效。
	handshakeFreshness = 180 * time.Second

	// watchdogInterval/rebuildAfter：WSS 连续断开超过 rebuildAfter 就整体重建隧道，
	// 用于网络切换后排除路由指向旧网关的情况。
	watchdogInterval = 10 * time.Second
	rebuildAfter     = 45 * time.Second

	configDirMode  = 0o700
	configFileMode = 0o600
)

var errNoConfig = errors.New("no client config imported yet")

// daemon 持有当前隧道；所有状态变更在 mu 下串行处理，避免 GUI 连点导致重复建隧道。
type daemon struct {
	configPath string

	mu      sync.Mutex
	tunnel  *tunnel
	lastErr error

	// wantConnected 表示用户希望保持连接，watchdog 只在此时重建隧道。
	wantConnected bool
}

// tunnel 是一次连接期间创建的资源，断开时按相反顺序释放。
type tunnel struct {
	device       *device.Device
	bind         *wsbind.Bind
	restoreNet   netcfg.RestoreFunc
	serverURL    string
	addresses    []string
	disconnected time.Time
}

func newDaemon(configPath string) *daemon {
	return &daemon{configPath: configPath}
}

// handle 实现 ipc.HandleFunc。
func (d *daemon) handle(ctx context.Context, req ipc.Request) ipc.Response {
	var err error

	switch req.Command {
	case ipc.CommandConnect:
		err = d.connect(ctx)
	case ipc.CommandDisconnect:
		err = d.disconnect()
	case ipc.CommandStatus:
	case ipc.CommandImportConfig:
		err = d.importConfig(req.Config)
	default:
		err = fmt.Errorf("unknown command %q", req.Command)
	}

	resp := ipc.Response{Status: d.status()}
	if err != nil {
		resp.Error = err.Error()
	}

	return resp
}

// connect 建立隧道；已连接时直接返回。
func (d *daemon) connect(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.wantConnected = true

	if d.tunnel != nil {
		return nil
	}

	t, err := d.buildTunnel(ctx)
	d.lastErr = err
	if err != nil {
		// 没有配置时重试没有意义，不交给 watchdog。
		if errors.Is(err, errNoConfig) {
			d.wantConnected = false
		}
		return err
	}

	d.tunnel = t
	return nil
}

// disconnect 断开隧道并停止自动重建。
func (d *daemon) disconnect() error {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.wantConnected = false
	d.lastErr = nil

	return d.teardownLocked()
}

func (d *daemon) teardownLocked() error {
	if d.tunnel == nil {
		return nil
	}

	t := d.tunnel
	d.tunnel = nil

	// 先还原路由和 DNS 再关网卡：网卡一关，系统就无法再按接口名撤销 DNS 设置。
	err := t.restoreNet()
	t.device.Close()

	return err
}

// buildTunnel 依次解析服务器地址、创建 TUN、启动 wireguard-go、应用网络配置；任一步失败都回滚。
func (d *daemon) buildTunnel(ctx context.Context) (*tunnel, error) {
	cfg, err := config.LoadClient(d.configPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errNoConfig
	}
	if err != nil {
		return nil, err
	}

	serverAddr, err := resolveServer(ctx, cfg.Transport.URL)
	if err != nil {
		return nil, err
	}

	dialConfig, err := newDialConfig(cfg, serverAddr)
	if err != nil {
		return nil, err
	}

	tunDevice, err := tun.CreateTUN(tunName, cfg.Interface.MTU)
	if err != nil {
		return nil, fmt.Errorf("create tun: %w", err)
	}

	interfaceName, err := tunDevice.Name()
	if err != nil {
		tunDevice.Close()
		return nil, fmt.Errorf("tun name: %w", err)
	}

	bind := wsbind.New(dialConfig)
	logger := device.NewLogger(device.LogLevelError, "wireguard: ")
	dev := device.NewDevice(tunDevice, bind, logger)

	if err := configureDevice(dev, cfg); err != nil {
		dev.Close()
		return nil, err
	}

	restoreNet, err := netcfg.Apply(netcfg.Settings{
		InterfaceName: interfaceName,
		InterfaceLUID: interfaceLUID(tunDevice),
		MTU:           cfg.Interface.MTU,
		Addresses:     cfg.Interface.Addresses,
		Routes:        cfg.Peer.AllowedIPs,
		DNS:           cfg.Interface.DNS,
		ServerAddrs:   []netip.Addr{serverAddr.Addr()},
	})
	if err != nil {
		dev.Close()
		return nil, fmt.Errorf("configure network: %w", err)
	}

	slog.Info("tunnel up", "interface", interfaceName, "server", serverAddr.String())

	addresses := make([]string, 0, len(cfg.Interface.Addresses))
	for _, address := range cfg.Interface.Addresses {
		addresses = append(addresses, address.String())
	}

	return &tunnel{
		device:     dev,
		bind:       bind,
		restoreNet: restoreNet,
		serverURL:  cfg.Transport.URL,
		addresses:  addresses,
	}, nil
}

func configureDevice(dev *device.Device, cfg *config.ClientConfig) error {
	uapi, err := cfg.UAPI()
	if err != nil {
		return err
	}

	if err := dev.IpcSet(uapi); err != nil {
		return fmt.Errorf("configure wireguard: %w", err)
	}

	if err := dev.Up(); err != nil {
		return fmt.Errorf("bring wireguard up: %w", err)
	}

	return nil
}

// newDialConfig 把配置转换为传输层参数；token 在每次拨号时用新的 nonce 重新签发。
func newDialConfig(cfg *config.ClientConfig, serverAddr netip.AddrPort) (transport.DialConfig, error) {
	secret, err := config.DecodeUserSecret(cfg.Transport.UserSecret)
	if err != nil {
		return transport.DialConfig{}, err
	}

	dialConfig := transport.DialConfig{
		URL:        cfg.Transport.URL,
		ServerAddr: serverAddr,
		NewToken: func() string {
			var nonce [auth.NonceSize]byte
			_, _ = rand.Read(nonce[:])
			return auth.Sign(cfg.Transport.UserID, secret, time.Now(), nonce)
		},
	}

	if strings.HasPrefix(cfg.Transport.URL, "wss://") {
		pin, err := cfg.Transport.CertPin()
		if err != nil {
			return transport.DialConfig{}, err
		}
		dialConfig.CertPin = pin
	}

	return dialConfig, nil
}

// resolveServer 解析 URL 中的主机，优先 IPv4（多数网络的 IPv4 更可靠）。
func resolveServer(ctx context.Context, rawURL string) (netip.AddrPort, error) {
	target, err := url.Parse(rawURL)
	if err != nil {
		return netip.AddrPort{}, err
	}

	port, err := urlPort(target)
	if err != nil {
		return netip.AddrPort{}, err
	}

	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()

	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", target.Hostname())
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("resolve %s: %w", target.Hostname(), err)
	}

	addr, err := pickAddr(addrs)
	if err != nil {
		return netip.AddrPort{}, fmt.Errorf("resolve %s: %w", target.Hostname(), err)
	}

	return netip.AddrPortFrom(addr, port), nil
}

func urlPort(target *url.URL) (uint16, error) {
	if target.Port() == "" {
		if target.Scheme == "ws" {
			return 80, nil
		}
		return 443, nil
	}

	port, err := strconv.ParseUint(target.Port(), 10, 16)
	if err != nil {
		return 0, fmt.Errorf("invalid port in url: %w", err)
	}

	return uint16(port), nil
}

func pickAddr(addrs []netip.Addr) (netip.Addr, error) {
	if len(addrs) == 0 {
		return netip.Addr{}, errors.New("no address found")
	}

	for _, addr := range addrs {
		if addr.Unmap().Is4() {
			return addr.Unmap(), nil
		}
	}

	return addrs[0], nil
}

// status 汇总隧道状态：WSS 已连接且握手未过期才算 connected。
func (d *daemon) status() ipc.Status {
	d.mu.Lock()
	defer d.mu.Unlock()

	status := ipc.Status{
		State:     ipc.StateDisconnected,
		HasConfig: fileExists(d.configPath),
		Version:   version,
	}

	if d.lastErr != nil {
		status.State = ipc.StateError
		status.Error = d.lastErr.Error()
	}

	if d.tunnel == nil {
		fillFromConfig(&status, d.configPath)
		return status
	}

	status.ServerURL = d.tunnel.serverURL
	status.Addresses = d.tunnel.addresses

	stats, err := readDeviceStats(d.tunnel.device)
	if err != nil {
		status.State = ipc.StateError
		status.Error = err.Error()
		return status
	}

	status.RxBytes = stats.rxBytes
	status.TxBytes = stats.txBytes
	status.LastHandshake = stats.lastHandshake

	handshakeFresh := !stats.lastHandshake.IsZero() && time.Since(stats.lastHandshake) < handshakeFreshness
	if d.tunnel.bind.IsConnected() && handshakeFresh {
		status.State = ipc.StateConnected
		return status
	}

	status.State = ipc.StateConnecting
	if bindErr := d.tunnel.bind.LastError(); bindErr != nil {
		status.Error = bindErr.Error()
	}

	return status
}

// fillFromConfig 在未连接时展示已导入配置的服务器和地址，配置无效时保持为空。
func fillFromConfig(status *ipc.Status, configPath string) {
	cfg, err := config.LoadClient(configPath)
	if err != nil {
		return
	}

	status.ServerURL = cfg.Transport.URL
	for _, address := range cfg.Interface.Addresses {
		status.Addresses = append(status.Addresses, address.String())
	}
}

// deviceStats 是从 wireguard-go UAPI 输出中提取的统计信息。
type deviceStats struct {
	rxBytes       uint64
	txBytes       uint64
	lastHandshake time.Time
}

func readDeviceStats(dev *device.Device) (deviceStats, error) {
	uapi, err := dev.IpcGet()
	if err != nil {
		return deviceStats{}, err
	}

	return parseDeviceStats(uapi), nil
}

// parseDeviceStats 解析 UAPI 的 key=value 输出；客户端只有一个 peer，直接累加即可。
func parseDeviceStats(uapi string) deviceStats {
	var stats deviceStats
	var handshakeSec int64
	var handshakeNsec int64

	for _, line := range strings.Split(uapi, "\n") {
		key, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}

		switch key {
		case "rx_bytes":
			n, _ := strconv.ParseUint(value, 10, 64)
			stats.rxBytes += n
		case "tx_bytes":
			n, _ := strconv.ParseUint(value, 10, 64)
			stats.txBytes += n
		case "last_handshake_time_sec":
			handshakeSec, _ = strconv.ParseInt(value, 10, 64)
		case "last_handshake_time_nsec":
			handshakeNsec, _ = strconv.ParseInt(value, 10, 64)
		}
	}

	if handshakeSec != 0 || handshakeNsec != 0 {
		stats.lastHandshake = time.Unix(handshakeSec, handshakeNsec)
	}

	return stats
}

// importConfig 校验 GUI 传来的配置，原子写入受保护的配置目录。
func (d *daemon) importConfig(raw []byte) error {
	if len(raw) == 0 {
		return errors.New("empty config")
	}

	if _, err := config.ParseClient(raw); err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(d.configPath), configDirMode); err != nil {
		return err
	}

	tmpPath := d.configPath + ".tmp"
	if err := os.WriteFile(tmpPath, raw, configFileMode); err != nil {
		return err
	}

	if err := os.Rename(tmpPath, d.configPath); err != nil {
		os.Remove(tmpPath)
		return err
	}

	slog.Info("client config imported", "path", d.configPath)
	return nil
}

// watchdog 在 WSS 长时间连不上时整体重建隧道，直到 ctx 结束。
func (d *daemon) watchdog(ctx context.Context) {
	ticker := time.NewTicker(watchdogInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		d.checkTunnel(ctx)
	}
}

func (d *daemon) checkTunnel(ctx context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if !d.wantConnected {
		return
	}

	if d.tunnel != nil {
		if d.tunnel.bind.IsConnected() {
			d.tunnel.disconnected = time.Time{}
			return
		}

		if d.tunnel.disconnected.IsZero() {
			d.tunnel.disconnected = time.Now()
			return
		}

		if time.Since(d.tunnel.disconnected) < rebuildAfter {
			return
		}

		slog.Warn("wss down too long, rebuilding tunnel")
		if err := d.teardownLocked(); err != nil {
			slog.Warn("teardown incomplete", "error", err)
		}
	}

	t, err := d.buildTunnel(ctx)
	d.lastErr = err
	if err != nil {
		slog.Warn("rebuild tunnel failed", "error", err)
		return
	}

	d.tunnel = t
}

// shutdown 在服务停止时调用，保证路由和 DNS 被还原。
func (d *daemon) shutdown() {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.wantConnected = false
	if err := d.teardownLocked(); err != nil {
		slog.Warn("teardown incomplete", "error", err)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
