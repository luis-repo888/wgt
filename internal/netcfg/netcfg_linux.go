package netcfg

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os/exec"
)

// linuxRoute 是 `ip -j route get` 输出中我们关心的字段。
type linuxRoute struct {
	Gateway string `json:"gateway"`
	Dev     string `json:"dev"`
}

// Apply 用 iproute2 设置地址和路由，DNS 交给 systemd-resolved（resolvectl）。
// 接口删除时内核会清掉它上面的地址和路由，所以 restore 只需撤销接口之外的修改。
func Apply(settings Settings) (RestoreFunc, error) {
	undo := &undoStack{}

	if err := applyLinux(settings, undo); err != nil {
		if undoErr := undo.run(); undoErr != nil {
			slog.Warn("netcfg rollback incomplete", "error", undoErr)
		}
		return nil, err
	}

	return undo.run, nil
}

func applyLinux(settings Settings, undo *undoStack) error {
	// 排除路由必须在加默认路由之前查询，否则查到的会是隧道自己。
	for _, serverAddr := range serversNeedingExclusion(settings.ServerAddrs, settings.Routes) {
		if err := addExclusionRoute(serverAddr, undo); err != nil {
			return err
		}
	}

	name := settings.InterfaceName
	if _, err := runCommand("ip", "link", "set", "dev", name, "mtu", fmt.Sprint(settings.MTU), "up"); err != nil {
		return err
	}

	for _, address := range settings.Addresses {
		if _, err := runCommand("ip", "address", "add", address.String(), "dev", name); err != nil {
			return err
		}
	}

	for _, route := range splitDefaultRoutes(settings.Routes) {
		if _, err := runCommand("ip", "route", "replace", route.String(), "dev", name); err != nil {
			return err
		}
	}

	return applyLinuxDNS(settings, undo)
}

// addExclusionRoute 让到服务器的流量继续走原来的出口。
func addExclusionRoute(serverAddr netip.Addr, undo *undoStack) error {
	output, err := runCommand("ip", "-j", "route", "get", serverAddr.String())
	if err != nil {
		return err
	}

	route, err := parseLinuxRouteGet([]byte(output))
	if err != nil {
		return err
	}

	args := []string{"route", "replace", hostPrefix(serverAddr).String()}
	if route.Gateway != "" {
		args = append(args, "via", route.Gateway)
	}
	args = append(args, "dev", route.Dev)

	if _, err := runCommand("ip", args...); err != nil {
		return err
	}

	undo.push(func() error {
		_, err := runCommand("ip", "route", "del", hostPrefix(serverAddr).String())
		return err
	})

	return nil
}

func parseLinuxRouteGet(output []byte) (linuxRoute, error) {
	var routes []linuxRoute
	if err := json.Unmarshal(output, &routes); err != nil {
		return linuxRoute{}, fmt.Errorf("parse ip route get output: %w", err)
	}

	if len(routes) == 0 || routes[0].Dev == "" {
		return linuxRoute{}, errors.New("no route to server")
	}

	return routes[0], nil
}

// applyLinuxDNS 只在配置了 DNS 时生效；没有 systemd-resolved 的系统只记警告，不阻止连接。
func applyLinuxDNS(settings Settings, undo *undoStack) error {
	if len(settings.DNS) == 0 {
		return nil
	}

	if _, err := exec.LookPath("resolvectl"); err != nil {
		slog.Warn("resolvectl not found, DNS settings skipped")
		return nil
	}

	args := []string{"dns", settings.InterfaceName}
	for _, server := range settings.DNS {
		args = append(args, server.String())
	}

	if _, err := runCommand("resolvectl", args...); err != nil {
		return err
	}

	// "~." 让所有域名都走这个接口的 DNS，防止全局隧道时 DNS 泄漏到本地网络。
	if hasDefaultRoute(settings.Routes) {
		if _, err := runCommand("resolvectl", "domain", settings.InterfaceName, "~."); err != nil {
			return err
		}
	}

	undo.push(func() error {
		// 接口可能已被删除，此时 resolved 已自动清理，忽略错误。
		_, _ = runCommand("resolvectl", "revert", settings.InterfaceName)
		return nil
	})

	return nil
}

// CleanupStale 在守护进程启动时调用；Linux 上 DNS 配在 TUN 网卡上，网卡随进程消失，没有需要清理的残留。
func CleanupStale() {}
