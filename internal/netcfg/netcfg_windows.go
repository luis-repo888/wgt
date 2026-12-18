package netcfg

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"

	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
)

// tunnelInterfaceMetric 取最小值，让隧道上的路由和 DNS 优先于物理网卡。
const tunnelInterfaceMetric = 0

// Apply 用 winipcfg（IP Helper API）设置地址、路由、接口跃点数和 DNS。
// wintun 网卡关闭时系统会清掉它上面的配置，restore 只需撤销物理网卡上的排除路由。
func Apply(settings Settings) (RestoreFunc, error) {
	undo := &undoStack{}

	if err := applyWindows(settings, undo); err != nil {
		if undoErr := undo.run(); undoErr != nil {
			slog.Warn("netcfg rollback incomplete", "error", undoErr)
		}
		return nil, err
	}

	return undo.run, nil
}

func applyWindows(settings Settings, undo *undoStack) error {
	luid := winipcfg.LUID(settings.InterfaceLUID)

	// 排除路由必须在加默认路由之前查询，否则查到的会是隧道自己。
	for _, serverAddr := range serversNeedingExclusion(settings.ServerAddrs, settings.Routes) {
		if err := addWindowsExclusionRoute(luid, serverAddr, undo); err != nil {
			return err
		}
	}

	if err := luid.SetIPAddresses(settings.Addresses); err != nil {
		return fmt.Errorf("set addresses: %w", err)
	}

	var routes []*winipcfg.RouteData
	for _, route := range splitDefaultRoutes(settings.Routes) {
		nextHop := netip.IPv4Unspecified()
		if route.Addr().Is6() {
			nextHop = netip.IPv6Unspecified()
		}
		routes = append(routes, &winipcfg.RouteData{Destination: route, NextHop: nextHop})
	}

	if err := luid.SetRoutes(routes); err != nil {
		return fmt.Errorf("set routes: %w", err)
	}

	for _, family := range []winipcfg.AddressFamily{windows.AF_INET, windows.AF_INET6} {
		if err := configureInterface(luid, family, settings.MTU); err != nil {
			return err
		}
	}

	return applyWindowsDNS(luid, settings)
}

// configureInterface 固定接口跃点数并设置 MTU；IPv6 未启用时查询会失败，直接跳过。
func configureInterface(luid winipcfg.LUID, family winipcfg.AddressFamily, mtu int) error {
	row, err := luid.IPInterface(family)
	if err != nil {
		return nil
	}

	row.UseAutomaticMetric = false
	row.Metric = tunnelInterfaceMetric
	row.NLMTU = uint32(mtu)

	// SitePrefixLength 必须为 0，否则 SetIpInterfaceEntry 会返回参数错误。
	row.SitePrefixLength = 0

	if err := row.Set(); err != nil {
		return fmt.Errorf("set interface metric/mtu: %w", err)
	}

	return nil
}

func applyWindowsDNS(luid winipcfg.LUID, settings Settings) error {
	var ipv4Servers []netip.Addr
	var ipv6Servers []netip.Addr
	for _, server := range settings.DNS {
		if server.Is4() {
			ipv4Servers = append(ipv4Servers, server)
		} else {
			ipv6Servers = append(ipv6Servers, server)
		}
	}

	if len(ipv4Servers) > 0 {
		if err := luid.SetDNS(windows.AF_INET, ipv4Servers, nil); err != nil {
			return fmt.Errorf("set ipv4 dns: %w", err)
		}
	}

	if len(ipv6Servers) > 0 {
		if err := luid.SetDNS(windows.AF_INET6, ipv6Servers, nil); err != nil {
			return fmt.Errorf("set ipv6 dns: %w", err)
		}
	}

	return nil
}

// addWindowsExclusionRoute 在物理网卡上为服务器 IP 加一条主机路由，下一跳沿用当前最优路由。
func addWindowsExclusionRoute(tunnelLUID winipcfg.LUID, serverAddr netip.Addr, undo *undoStack) error {
	family := winipcfg.AddressFamily(windows.AF_INET)
	if serverAddr.Is6() {
		family = windows.AF_INET6
	}

	table, err := winipcfg.GetIPForwardTable2(family)
	if err != nil {
		return fmt.Errorf("read route table: %w", err)
	}

	best, err := bestRouteFor(table, serverAddr, tunnelLUID)
	if err != nil {
		return err
	}

	destination := hostPrefix(serverAddr)
	nextHop := best.NextHop.Addr()

	// 守护进程上次异常退出会留下同一条路由，这时查到的最优路由就是它自己：已存在等于已经加好，
	// 照常登记撤销，断开时一并删掉。
	err = best.InterfaceLUID.AddRoute(destination, nextHop, best.Metric)
	if err != nil && !errors.Is(err, windows.ERROR_OBJECT_ALREADY_EXISTS) {
		return fmt.Errorf("add exclusion route: %w", err)
	}

	physicalLUID := best.InterfaceLUID
	undo.push(func() error {
		return physicalLUID.DeleteRoute(destination, nextHop)
	})

	return nil
}

// bestRouteFor 按最长前缀匹配、再按跃点数选出到 addr 的路由，跳过隧道自身。
func bestRouteFor(table []winipcfg.MibIPforwardRow2, addr netip.Addr, tunnelLUID winipcfg.LUID) (*winipcfg.MibIPforwardRow2, error) {
	var best *winipcfg.MibIPforwardRow2
	for i := range table {
		row := &table[i]
		if row.InterfaceLUID == tunnelLUID || row.Loopback {
			continue
		}

		prefix := row.DestinationPrefix.Prefix()
		if !prefix.Contains(addr) {
			continue
		}

		if best == nil || isBetterRoute(row, best) {
			best = row
		}
	}

	if best == nil {
		return nil, errors.New("no route to server")
	}

	return best, nil
}

func isBetterRoute(candidate *winipcfg.MibIPforwardRow2, current *winipcfg.MibIPforwardRow2) bool {
	candidateBits := candidate.DestinationPrefix.Prefix().Bits()
	currentBits := current.DestinationPrefix.Prefix().Bits()
	if candidateBits != currentBits {
		return candidateBits > currentBits
	}

	return candidate.Metric < current.Metric
}

// CleanupStale 在守护进程启动时调用；Windows 上 DNS 配在 wintun 网卡上，网卡随进程消失，没有需要清理的残留。
func CleanupStale() {}
