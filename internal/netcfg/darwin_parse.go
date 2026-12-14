package netcfg

import (
	"bufio"
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// 本文件是 macOS 网络配置用到的纯解析逻辑，不带平台后缀，以便在任何平台上跑单测。

// dnsServiceKey 是写入 SystemConfiguration 动态存储的 DNS 配置键，断开时整体删除即可还原。
const dnsServiceKey = "State:/Network/Service/wgt-tunnel/DNS"

// darwinRoute 是 `route -n get` 输出中我们关心的字段。
type darwinRoute struct {
	gateway string
	iface   string
}

// parseDarwinRouteGet 解析形如 "   gateway: 192.168.1.1" / "  interface: en0" 的输出。
func parseDarwinRouteGet(output string) (darwinRoute, error) {
	var route darwinRoute

	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		key, value, found := strings.Cut(strings.TrimSpace(scanner.Text()), ":")
		if !found {
			continue
		}

		switch strings.TrimSpace(key) {
		case "gateway":
			route.gateway = strings.TrimSpace(value)
		case "interface":
			route.iface = strings.TrimSpace(value)
		}
	}

	if route.iface == "" {
		return route, errors.New("no route to server")
	}

	return route, nil
}

func buildScutilDNSScript(servers []netip.Addr) string {
	addresses := make([]string, 0, len(servers))
	for _, server := range servers {
		addresses = append(addresses, server.String())
	}

	var script strings.Builder
	script.WriteString("d.init\n")
	fmt.Fprintf(&script, "d.add ServerAddresses * %s\n", strings.Join(addresses, " "))
	script.WriteString("d.add SupplementalMatchDomains * \"\"\n")
	fmt.Fprintf(&script, "set %s\n", dnsServiceKey)
	return script.String()
}
