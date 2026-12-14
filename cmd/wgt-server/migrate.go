package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wgt/internal/config"
)

const (
	wireGuardConfigDir = "/etc/wireguard"
	wgConfMode         = 0o600
)

// wgConfPeer 是从 wg0.conf 的 [Peer] 段解析出的一个 peer，Name 来自段内的 "# <user-id>" 注释（旧版 add-peer 的写法）。
type wgConfPeer struct {
	Name         string
	PublicKey    string
	PresharedKey string
	AllowedIP    netip.Prefix
}

// wgConf 是 wg0.conf 中 migrate 需要的内容。
type wgConf struct {
	Address netip.Prefix
	Peers   []wgConfPeer

	// InterfaceOnly 是去掉所有 [Peer] 段后的文件内容，迁移后写回。
	InterfaceOnly string
}

// migrateUsers 把旧版部署里 wg0.conf 的 [Peer] 段导入 server.json，并从 wg0.conf 删掉这些段（先备份）。
// 之后 peer 只由 wgt-server 按 server.json 管理。
func migrateUsers(args []string) error {
	flags := flag.NewFlagSet("user migrate", flag.ContinueOnError)
	configPath := flags.String("config", defaultConfigPath, "server config file")
	wgConfPath := flags.String("wg-conf", "", "wg-quick config to import peers from (default: /etc/wireguard/<interface>.conf)")
	if err := flags.Parse(args); err != nil {
		return err
	}

	unlock, err := lockConfig(*configPath)
	if err != nil {
		return err
	}
	defer unlock()

	cfg, err := config.LoadServer(*configPath)
	if err != nil {
		return err
	}

	if *wgConfPath == "" {
		*wgConfPath = filepath.Join(wireGuardConfigDir, cfg.WireGuardInterface+".conf")
	}

	raw, err := os.ReadFile(*wgConfPath)
	if err != nil {
		return err
	}

	conf, err := parseWGConf(string(raw))
	if err != nil {
		return fmt.Errorf("parse %s: %w", *wgConfPath, err)
	}

	migrated, err := mergeWGConfPeers(cfg, conf)
	if err != nil {
		return err
	}

	// 先保存 server.json（会校验）：校验不过时 wg0.conf 保持原样。
	if err := config.SaveServer(*configPath, cfg); err != nil {
		return err
	}

	if err := rewriteWGConf(*wgConfPath, string(raw), conf.InterfaceOnly); err != nil {
		return err
	}

	if err := applyServerState(cfg); err != nil {
		return err
	}

	fmt.Printf("migrated %d user(s); peers are now managed from %s\n", migrated, *configPath)
	return nil
}

// mergeWGConfPeers 把 wg0.conf 里的 peer 按名字填进对应用户，返回迁移的用户数。
// 有无法对应到用户的 peer 时报错：继续的话，同步会把这些 peer 删掉，对应的人就连不上了。
func mergeWGConfPeers(cfg *config.ServerConfig, conf wgConf) (int, error) {
	if !cfg.TunnelCIDR.IsValid() {
		if !conf.Address.IsValid() {
			return 0, errors.New("tunnel_cidr is not set and wg conf has no [Interface] Address")
		}
		cfg.TunnelCIDR = conf.Address
	}

	var unmatched []string
	migrated := 0
	for _, peer := range conf.Peers {
		index := findUser(cfg, peer.Name)
		if peer.Name == "" || index < 0 {
			unmatched = append(unmatched, peer.PublicKey)
			continue
		}

		user := &cfg.Users[index]
		if user.HasPeer() {
			continue
		}

		user.PublicKey = peer.PublicKey
		user.PresharedKey = peer.PresharedKey
		user.Address = peer.AllowedIP
		migrated++
	}

	if len(unmatched) > 0 {
		return 0, fmt.Errorf("peers without a matching user (add a '# <user-id>' comment line in their [Peer] section, or remove them): %s",
			strings.Join(unmatched, ", "))
	}

	for _, user := range cfg.Users {
		if !user.HasPeer() {
			fmt.Fprintf(os.Stderr, "warning: user %s has no [Peer] in the wg conf; it cannot connect until re-added\n", user.ID)
		}
	}

	return migrated, nil
}

// rewriteWGConf 先把原文件备份到 <path>.bak-<时间戳>，再写入只含 [Interface] 的内容。
func rewriteWGConf(path string, original string, interfaceOnly string) error {
	backupPath := fmt.Sprintf("%s.bak-%s", path, time.Now().Format("20060102-150405"))
	if err := os.WriteFile(backupPath, []byte(original), wgConfMode); err != nil {
		return fmt.Errorf("backup wg conf: %w", err)
	}

	if err := os.WriteFile(path, []byte(interfaceOnly), wgConfMode); err != nil {
		return fmt.Errorf("rewrite wg conf: %w", err)
	}

	fmt.Printf("wg conf backed up to %s\n", backupPath)
	return nil
}

// parseWGConf 解析 wg-quick 配置文件，只认 migrate 需要的几个键。
func parseWGConf(content string) (wgConf, error) {
	var conf wgConf
	var interfaceLines []string
	var current *wgConfPeer
	inPeer := false

	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)

		if strings.HasPrefix(trimmed, "[") {
			inPeer = strings.EqualFold(trimmed, "[Peer]")
			if inPeer {
				conf.Peers = append(conf.Peers, wgConfPeer{})
				current = &conf.Peers[len(conf.Peers)-1]
				continue
			}
		}

		if !inPeer {
			interfaceLines = append(interfaceLines, line)
			if err := parseInterfaceLine(&conf, trimmed); err != nil {
				return wgConf{}, err
			}
			continue
		}

		if err := parsePeerLine(current, trimmed); err != nil {
			return wgConf{}, err
		}
	}

	if err := scanner.Err(); err != nil {
		return wgConf{}, err
	}

	for i, peer := range conf.Peers {
		if peer.PublicKey == "" || !peer.AllowedIP.IsValid() {
			return wgConf{}, fmt.Errorf("[Peer] #%d: PublicKey and a single /32 AllowedIPs are required", i+1)
		}
	}

	conf.InterfaceOnly = strings.TrimRight(strings.Join(interfaceLines, "\n"), "\n") + "\n"
	return conf, nil
}

func parseInterfaceLine(conf *wgConf, line string) error {
	key, value, found := splitWGConfLine(line)
	if !found || !strings.EqualFold(key, "Address") {
		return nil
	}

	// 只取第一个 IPv4 地址；隧道目前只支持 IPv4。
	for _, item := range strings.Split(value, ",") {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(item))
		if err != nil {
			return fmt.Errorf("[Interface] Address: %w", err)
		}
		if prefix.Addr().Is4() && !conf.Address.IsValid() {
			conf.Address = prefix
		}
	}

	return nil
}

func parsePeerLine(peer *wgConfPeer, line string) error {
	if strings.HasPrefix(line, "#") {
		if peer.Name == "" {
			peer.Name = strings.TrimSpace(strings.TrimPrefix(line, "#"))
		}
		return nil
	}

	key, value, found := splitWGConfLine(line)
	if !found {
		return nil
	}

	switch strings.ToLower(key) {
	case "publickey":
		peer.PublicKey = value
	case "presharedkey":
		peer.PresharedKey = value
	case "allowedips":
		prefix, err := netip.ParsePrefix(value)
		if err != nil || !prefix.Addr().Is4() || prefix.Bits() != 32 {
			return fmt.Errorf("[Peer] AllowedIPs %q: must be a single IPv4 /32", value)
		}
		peer.AllowedIP = prefix
	}

	return nil
}

// splitWGConfLine 拆出 "Key = Value"，忽略空行和注释。
func splitWGConfLine(line string) (string, string, bool) {
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}

	key, value, found := strings.Cut(line, "=")
	if !found {
		return "", "", false
	}

	return strings.TrimSpace(key), strings.TrimSpace(value), true
}
