package main

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"wgt/internal/config"
	"wgt/internal/ipc"
)

var errServerExists = errors.New("server already exists")

// applyServerEdits 把 GUI 编辑的路由写进配置并整体校验；名称由调用方处理。
// 路由允许带首尾空白（来自多行文本框），空行跳过。
func applyServerEdits(cfg *config.ClientConfig, edits ipc.ServerEdits) error {
	allowedIPs, err := parsePrefixes(edits.AllowedIPs)
	if err != nil {
		return fmt.Errorf("allowed_ips: %w", err)
	}

	cfg.Peer.AllowedIPs = allowedIPs

	return cfg.Validate()
}

// parsePrefixes 解析网段列表；写成单个地址时按 /32（IPv6 为 /128）处理，与 wg-quick 一致。
func parsePrefixes(values []string) ([]netip.Prefix, error) {
	var prefixes []netip.Prefix
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}

		if !strings.Contains(value, "/") {
			addr, err := netip.ParseAddr(value)
			if err != nil {
				return nil, err
			}
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}

		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, err
		}
		prefixes = append(prefixes, prefix.Masked())
	}

	return prefixes, nil
}

// summarizeServer 把配置里供编辑对话框预填的字段填进列表条目。
func summarizeServer(summary *ipc.ServerSummary, cfg *config.ClientConfig) {
	summary.ServerURL = cfg.Transport.URL

	for _, address := range cfg.Interface.Addresses {
		summary.Addresses = append(summary.Addresses, address.String())
	}

	for _, prefix := range cfg.Peer.AllowedIPs {
		summary.AllowedIPs = append(summary.AllowedIPs, prefix.String())
	}
}
