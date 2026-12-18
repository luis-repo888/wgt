package netcfg

import (
	"fmt"
	"log/slog"
	"net/netip"
	"os/exec"
	"strings"
)

// Apply 用 ifconfig/route 设置地址和路由，DNS 通过 scutil 设置。
// utun 关闭时系统会清掉它上面的地址和路由，restore 只需撤销排除路由和 DNS。
func Apply(settings Settings) (RestoreFunc, error) {
	undo := &undoStack{}

	if err := applyDarwin(settings, undo); err != nil {
		if undoErr := undo.run(); undoErr != nil {
			slog.Warn("netcfg rollback incomplete", "error", undoErr)
		}
		return nil, err
	}

	return undo.run, nil
}

func applyDarwin(settings Settings, undo *undoStack) error {
	// 排除路由必须在加默认路由之前查询，否则查到的会是隧道自己。
	for _, serverAddr := range serversNeedingExclusion(settings.ServerAddrs, settings.Routes) {
		if err := addDarwinExclusionRoute(serverAddr, undo); err != nil {
			return err
		}
	}

	name := settings.InterfaceName
	if _, err := runCommand("ifconfig", name, "mtu", fmt.Sprint(settings.MTU)); err != nil {
		return err
	}

	for _, address := range settings.Addresses {
		var args []string
		if address.Addr().Is4() {
			// utun 是点对点接口，IPv4 地址需要同时给出对端地址，这里与 wg-quick 一样用自身地址。
			args = []string{name, "inet", address.String(), address.Addr().String(), "alias"}
		} else {
			args = []string{name, "inet6", address.String(), "alias"}
		}

		if _, err := runCommand("ifconfig", args...); err != nil {
			return err
		}
	}

	for _, route := range splitDefaultRoutes(settings.Routes) {
		if _, err := runCommand("route", "-q", "-n", "add", familyFlag(route.Addr()), route.String(), "-interface", name); err != nil {
			return err
		}
	}

	return applyDarwinDNS(settings, undo)
}

func addDarwinExclusionRoute(serverAddr netip.Addr, undo *undoStack) error {
	family := familyFlag(serverAddr)

	output, err := runCommand("route", "-n", "get", family, serverAddr.String())
	if err != nil {
		return err
	}

	route, err := parseDarwinRouteGet(output)
	if err != nil {
		return err
	}

	destination := hostPrefix(serverAddr).String()
	args := []string{"-q", "-n", "add", family, destination}
	if route.gateway != "" {
		args = append(args, route.gateway)
	} else {
		args = append(args, "-interface", route.iface)
	}

	// 守护进程上次异常退出会留下同一条路由，再 add 会报 File exists；先删一次（通常并不存在，忽略失败），
	// 效果等同 Linux 上的 ip route replace。
	_, _ = runCommand("route", "-q", "-n", "delete", family, destination)

	if _, err := runCommand("route", args...); err != nil {
		return err
	}

	undo.push(func() error {
		_, err := runCommand("route", "-q", "-n", "delete", family, destination)
		return err
	})

	return nil
}

func familyFlag(addr netip.Addr) string {
	if addr.Is4() {
		return "-inet"
	}

	return "-inet6"
}

// applyDarwinDNS 写入一个 supplemental 匹配所有域名的 DNS 配置，使查询走隧道内的 DNS。
func applyDarwinDNS(settings Settings, undo *undoStack) error {
	if len(settings.DNS) == 0 {
		return nil
	}

	if _, err := runScutil(buildScutilDNSScript(settings.DNS)); err != nil {
		return err
	}

	undo.push(func() error {
		_, err := runScutil(fmt.Sprintf("remove %s\n", dnsServiceKey))
		return err
	})

	return nil
}

// CleanupStale 在守护进程启动时调用，删掉上次异常退出留下的 DNS 配置：
// 动态存储里的键不随进程消失，留着的话系统 DNS 会一直指向隧道内已经不通的地址。
func CleanupStale() {
	// 键通常不存在，scutil 这时只打印提示；真的失败也不影响启动，记下来即可。
	if _, err := runScutil(fmt.Sprintf("remove %s\n", dnsServiceKey)); err != nil {
		slog.Warn("remove stale dns config failed", "error", err)
	}
}

func runScutil(script string) (string, error) {
	cmd := exec.Command("scutil")
	cmd.Stdin = strings.NewReader(script)

	output, err := cmd.CombinedOutput()
	if err != nil {
		return string(output), fmt.Errorf("scutil: %w: %s", err, strings.TrimSpace(string(output)))
	}

	return string(output), nil
}
