// Package netcfg 在各平台上为 TUN 网卡配置地址、路由和 DNS，并在断开时还原。
package netcfg

import (
	"errors"
	"net/netip"
)

// Settings 是要应用到系统上的网络配置。
type Settings struct {
	InterfaceName string
	MTU           int
	Addresses     []netip.Prefix
	Routes        []netip.Prefix
	DNS           []netip.Addr

	// InterfaceLUID 只在 Windows 上使用，来自 wintun 网卡。
	InterfaceLUID uint64

	// ServerAddrs 是 WSS 服务器解析出的真实 IP，必须走原默认网关，
	// 否则全局路由会把隧道自身的 TCP 流量绕回隧道，形成环路。
	ServerAddrs []netip.Addr
}

// RestoreFunc 撤销 Apply 做过的所有修改。
type RestoreFunc func() error

// undoStack 记录已完成的修改，按相反顺序撤销；Apply 中途失败时也用它回滚。
type undoStack struct {
	steps []func() error
}

func (u *undoStack) push(step func() error) {
	u.steps = append(u.steps, step)
}

// run 依次执行全部撤销步骤，单步失败不中断，最后汇总错误。
func (u *undoStack) run() error {
	var errs []error
	for i := len(u.steps) - 1; i >= 0; i-- {
		if err := u.steps[i](); err != nil {
			errs = append(errs, err)
		}
	}
	u.steps = nil

	return errors.Join(errs...)
}

// splitDefaultRoutes 把默认路由拆成两条 /1，比原默认路由更具体从而优先生效，
// 又不需要删除或修改系统原有的默认路由，断开后无需恢复。
func splitDefaultRoutes(routes []netip.Prefix) []netip.Prefix {
	var result []netip.Prefix
	for _, route := range routes {
		route = route.Masked()

		switch {
		case route.Bits() == 0 && route.Addr().Is4():
			result = append(result,
				netip.MustParsePrefix("0.0.0.0/1"),
				netip.MustParsePrefix("128.0.0.0/1"))
		case route.Bits() == 0 && route.Addr().Is6():
			result = append(result,
				netip.MustParsePrefix("::/1"),
				netip.MustParsePrefix("8000::/1"))
		default:
			result = append(result, route)
		}
	}

	return result
}

// hasDefaultRoute 判断是否为全局隧道；全局隧道时 DNS 也要全部走隧道。
func hasDefaultRoute(routes []netip.Prefix) bool {
	for _, route := range routes {
		if route.Bits() == 0 {
			return true
		}
	}

	return false
}

// serversNeedingExclusion 返回落在隧道路由范围内、需要加排除路由的服务器地址。
// 不在范围内的地址本来就走系统路由；给它们固定网关反而会在切换网络后指向旧网关，
// 要等 watchdog 重建隧道才能恢复。
func serversNeedingExclusion(servers []netip.Addr, routes []netip.Prefix) []netip.Addr {
	var result []netip.Addr
	for _, server := range servers {
		for _, route := range routes {
			if route.Contains(server) {
				result = append(result, server)
				break
			}
		}
	}

	return result
}

// hostPrefix 返回只包含单个地址的前缀（/32 或 /128）。
func hostPrefix(addr netip.Addr) netip.Prefix {
	return netip.PrefixFrom(addr, addr.BitLen())
}
