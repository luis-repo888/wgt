package main

import (
	"context"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"wgt/internal/config"
)

const (
	// limitDefaultKeyword 用在 user limit 里，表示改回使用全局默认限额。
	limitDefaultKeyword = "default"

	// limitUnset 是 -limit 参数的默认值，表示没有单独设置限额。
	limitUnset = -1

	adminCallTimeout = 5 * time.Second
)

var errUserUsage = errors.New(`usage:
  wgt-server user add [-config path] [-address ip/32] [-limit mbps] [-out file] <user-id>
  wgt-server user del [-config path] <user-id>
  wgt-server user limit [-config path] <user-id> <mbps|default>
  wgt-server user list [-config path]
  wgt-server user migrate [-config path] [-wg-conf path]`)

// runUserCommand 分发 user add / del / limit / list / migrate 子命令。
func runUserCommand(args []string) error {
	if len(args) == 0 {
		return errUserUsage
	}

	switch args[0] {
	case "add":
		return addUser(args[1:])
	case "del":
		return deleteUser(args[1:])
	case "limit":
		return setUserLimit(args[1:])
	case "list":
		return listUsers(args[1:])
	case "migrate":
		return migrateUsers(args[1:])
	default:
		return errUserUsage
	}
}

// addUserOptions 是 user add 的参数。
type addUserOptions struct {
	configPath string
	address    string
	limitMbps  int
	outPath    string
	userID     string
}

func parseAddUserOptions(args []string) (addUserOptions, error) {
	flags := flag.NewFlagSet("user add", flag.ContinueOnError)
	configPath := flags.String("config", defaultConfigPath, "server config file")
	address := flags.String("address", "", "client tunnel address (default: first free address in tunnel_cidr)")
	limitMbps := flags.Int("limit", limitUnset, "bandwidth limit in Mbit/s for each direction, 0 = unlimited (default: default_limit_mbps)")
	outPath := flags.String("out", "", "client config output file (default: <user-id>.json)")
	if err := flags.Parse(args); err != nil {
		return addUserOptions{}, err
	}

	if flags.NArg() != 1 {
		return addUserOptions{}, errUserUsage
	}

	options := addUserOptions{
		configPath: *configPath,
		address:    *address,
		limitMbps:  *limitMbps,
		outPath:    *outPath,
		userID:     flags.Arg(0),
	}
	if options.outPath == "" {
		options.outPath = options.userID + ".json"
	}

	if !config.ValidUserID(options.userID) {
		return addUserOptions{}, fmt.Errorf("invalid user id %q", options.userID)
	}

	if options.limitMbps < limitUnset {
		return addUserOptions{}, errors.New("-limit: must not be negative")
	}

	return options, nil
}

// addUser 生成密钥、写客户端配置、把用户加进 server.json，再同步到 WireGuard 和限速规则。
func addUser(args []string) error {
	options, err := parseAddUserOptions(args)
	if err != nil {
		return err
	}

	var added config.UserConfig
	var defaultMbps int
	err = modifyServerConfig(options.configPath, func(cfg *config.ServerConfig) error {
		defaultMbps = cfg.DefaultLimitMbps

		user, clientConfig, err := newUser(cfg, options)
		if err != nil {
			return err
		}

		// 先写客户端配置再改服务端：写失败时服务端不会多出一个没人持有密钥的用户。
		if err := writeClientConfig(options.outPath, clientConfig); err != nil {
			return err
		}

		cfg.Users = append(cfg.Users, user)
		added = user
		return nil
	})
	if err != nil {
		return err
	}

	fmt.Printf("user %s added: address %s, limit %s\n", added.ID, added.Address, describeUserLimit(added, defaultMbps, true))
	fmt.Printf("client config written to %s (contains private keys, send it securely)\n", options.outPath)
	return nil
}

// newUser 分配地址、生成密钥，返回服务端记录和客户端配置。
func newUser(cfg *config.ServerConfig, options addUserOptions) (config.UserConfig, *config.ClientConfig, error) {
	if findUser(cfg, options.userID) >= 0 {
		return config.UserConfig{}, nil, fmt.Errorf("user %q already exists", options.userID)
	}

	address, err := pickUserAddress(cfg, options.address)
	if err != nil {
		return config.UserConfig{}, nil, err
	}

	keys, err := generatePeerKeys()
	if err != nil {
		return config.UserConfig{}, nil, err
	}

	clientConfig := buildClientConfig(cfg.ClientDefaults, options.userID, address, keys)
	if err := clientConfig.Validate(); err != nil {
		return config.UserConfig{}, nil, fmt.Errorf("generated client config is invalid, check client_defaults: %w", err)
	}

	user := config.UserConfig{
		ID:           options.userID,
		Secret:       keys.userSecret,
		PublicKey:    keys.publicKey,
		PresharedKey: keys.presharedKey,
		Address:      address,
	}
	if options.limitMbps != limitUnset {
		limit := options.limitMbps
		user.LimitMbps = &limit
	}

	return user, clientConfig, nil
}

// pickUserAddress 使用指定地址，或者从隧道网段里自动分配。
func pickUserAddress(cfg *config.ServerConfig, requested string) (netip.Prefix, error) {
	if requested != "" {
		address, err := netip.ParsePrefix(requested)
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("-address: %w", err)
		}
		return address, nil
	}

	if !cfg.TunnelCIDR.IsValid() {
		return netip.Prefix{}, errors.New("tunnel_cidr is not set in server config: pass -address, or run 'wgt-server user migrate' first")
	}

	used := make([]netip.Addr, 0, len(cfg.Users))
	for _, user := range cfg.Users {
		if user.Address.IsValid() {
			used = append(used, user.Address.Addr())
		}
	}

	return allocateAddress(cfg.TunnelCIDR, used)
}

// allocateAddress 在隧道网段里找第一个没被占用的主机地址；服务端地址、网络地址和广播地址不分配。
func allocateAddress(tunnel netip.Prefix, used []netip.Addr) (netip.Prefix, error) {
	if !tunnel.Addr().Is4() {
		return netip.Prefix{}, errors.New("tunnel_cidr: only IPv4 is supported")
	}

	taken := map[netip.Addr]bool{tunnel.Addr(): true}
	for _, addr := range used {
		taken[addr] = true
	}

	network := tunnel.Masked().Addr()
	hostCount := uint32(1) << (32 - tunnel.Bits())
	base := binary.BigEndian.Uint32(network.AsSlice())

	// 跳过第一个（网络地址）和最后一个（广播地址）。
	for offset := uint32(1); offset+1 < hostCount; offset++ {
		var raw [4]byte
		binary.BigEndian.PutUint32(raw[:], base+offset)
		candidate := netip.AddrFrom4(raw)
		if !taken[candidate] {
			return netip.PrefixFrom(candidate, 32), nil
		}
	}

	return netip.Prefix{}, fmt.Errorf("no free address left in %s", tunnel)
}

// deleteUser 从 server.json 删除用户；同步后它的 peer 和限速规则被删掉，在线连接被断开。
func deleteUser(args []string) error {
	flags := flag.NewFlagSet("user del", flag.ContinueOnError)
	configPath := flags.String("config", defaultConfigPath, "server config file")
	if err := flags.Parse(args); err != nil {
		return err
	}

	if flags.NArg() != 1 {
		return errUserUsage
	}
	userID := flags.Arg(0)

	err := modifyServerConfig(*configPath, func(cfg *config.ServerConfig) error {
		index := findUser(cfg, userID)
		if index < 0 {
			return fmt.Errorf("user %q not found", userID)
		}

		cfg.Users = append(cfg.Users[:index], cfg.Users[index+1:]...)
		return nil
	})
	if err != nil {
		return err
	}

	fmt.Printf("user %s deleted; its client config no longer works\n", userID)
	return nil
}

// setUserLimit 修改单个用户的限额，"default" 表示改回全局默认。
func setUserLimit(args []string) error {
	flags := flag.NewFlagSet("user limit", flag.ContinueOnError)
	configPath := flags.String("config", defaultConfigPath, "server config file")
	if err := flags.Parse(args); err != nil {
		return err
	}

	if flags.NArg() != 2 {
		return errUserUsage
	}
	userID := flags.Arg(0)

	limit, err := parseLimitArg(flags.Arg(1))
	if err != nil {
		return err
	}

	var defaultMbps int
	var updated config.UserConfig
	err = modifyServerConfig(*configPath, func(cfg *config.ServerConfig) error {
		index := findUser(cfg, userID)
		if index < 0 {
			return fmt.Errorf("user %q not found", userID)
		}

		cfg.Users[index].LimitMbps = limit
		updated = cfg.Users[index]
		defaultMbps = cfg.DefaultLimitMbps
		return nil
	})
	if err != nil {
		return err
	}

	fmt.Printf("user %s limit: %s\n", userID, describeUserLimit(updated, defaultMbps, true))
	return nil
}

// parseLimitArg 解析 "default" 或非负整数（Mbit/s）。
func parseLimitArg(raw string) (*int, error) {
	if raw == limitDefaultKeyword {
		return nil, nil
	}

	mbps, err := strconv.Atoi(raw)
	if err != nil || mbps < 0 {
		return nil, fmt.Errorf("limit must be a non-negative number of Mbit/s or %q", limitDefaultKeyword)
	}

	return &mbps, nil
}

// listUsers 打印所有用户的地址、限额、在线状态和本次启动以来的流量。
func listUsers(args []string) error {
	flags := flag.NewFlagSet("user list", flag.ContinueOnError)
	configPath := flags.String("config", defaultConfigPath, "server config file")
	if err := flags.Parse(args); err != nil {
		return err
	}

	cfg, err := config.LoadServer(*configPath)
	if err != nil {
		return err
	}

	stats := make(map[string]UserStats)
	ctx, cancel := context.WithTimeout(context.Background(), adminCallTimeout)
	defer cancel()

	resp, adminErr := callAdmin(ctx, AdminRequest{Command: AdminStats})
	if adminErr == nil {
		for _, user := range resp.Users {
			stats[user.ID] = user
		}
	} else {
		fmt.Fprintln(os.Stderr, "warning: wgt-server is not running, online status unavailable:", adminErr)
	}

	fmt.Print(formatUserList(cfg, stats, adminErr == nil))
	return nil
}

// formatUserList 按用户 ID 排序输出表格；hasStats 为 false 时在线和流量列显示 "?"。
func formatUserList(cfg *config.ServerConfig, stats map[string]UserStats, hasStats bool) string {
	users := append([]config.UserConfig(nil), cfg.Users...)
	sort.Slice(users, func(i, j int) bool { return users[i].ID < users[j].ID })

	var raw strings.Builder
	raw.WriteString("USER\tADDRESS\tLIMIT\tONLINE\tDOWN TOTAL\tUP TOTAL\n")

	for _, user := range users {
		address := "-"
		if user.Address.IsValid() {
			address = user.Address.Addr().String()
		}

		online, down, up := "?", "?", "?"
		if hasStats {
			userStats := stats[user.ID]
			online = strconv.Itoa(len(userStats.Sessions))
			down = formatBytes(userStats.TxBytes)
			up = formatBytes(userStats.RxBytes)
		}

		fmt.Fprintf(&raw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			user.ID, address, describeUserLimit(user, cfg.DefaultLimitMbps, true), online, down, up)
	}

	return alignColumns(raw.String())
}

// alignColumns 用 tabwriter 把以 tab 分隔的行按列对齐；写内存不会失败，万一失败就返回未对齐的原文。
func alignColumns(raw string) string {
	var out strings.Builder
	table := tabwriter.NewWriter(&out, 0, 0, 2, ' ', 0)
	if _, err := table.Write([]byte(raw)); err != nil {
		return raw
	}

	if err := table.Flush(); err != nil {
		return raw
	}

	return out.String()
}

// describeUserLimit 把限额写成给人看的文字；showDefault 时标出用的是全局默认值。
func describeUserLimit(user config.UserConfig, defaultMbps int, showDefault bool) string {
	mbps := user.EffectiveLimitMbps(defaultMbps)

	text := "unlimited"
	if mbps > 0 {
		text = fmt.Sprintf("%d Mbit/s", mbps)
	}

	if showDefault && user.LimitMbps == nil {
		text += " (default)"
	}

	return text
}

func findUser(cfg *config.ServerConfig, userID string) int {
	for i, user := range cfg.Users {
		if user.ID == userID {
			return i
		}
	}

	return -1
}

// modifyServerConfig 在文件锁内读取、修改、保存 server.json，然后把结果同步到 WireGuard、限速规则和运行中的服务。
// 同步放在锁内，保证两条并发的 user 命令不会交错地改 wg0 和 tc。
func modifyServerConfig(configPath string, mutate func(cfg *config.ServerConfig) error) error {
	unlock, err := lockConfig(configPath)
	if err != nil {
		return err
	}
	defer unlock()

	cfg, err := config.LoadServer(configPath)
	if err != nil {
		return err
	}

	if err := mutate(cfg); err != nil {
		return err
	}

	if err := config.SaveServer(configPath, cfg); err != nil {
		return err
	}

	return applyServerState(cfg)
}

// applyServerState 把 server.json 同步到 WireGuard peer 和限速规则，再通知运行中的 wgt-server 重新加载。
// wgt-server 没在运行时只给出提示：它下次启动时会读到新配置。
func applyServerState(cfg *config.ServerConfig) error {
	if err := syncServerState(cfg); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), adminCallTimeout)
	defer cancel()

	resp, err := callAdmin(ctx, AdminRequest{Command: AdminReload})
	if err != nil {
		fmt.Fprintln(os.Stderr, "warning: wgt-server is not running, changes take effect when it starts:", err)
		return nil
	}

	if resp.Error != "" {
		return fmt.Errorf("wgt-server reload: %s", resp.Error)
	}

	return nil
}

// syncServerState 同步 WireGuard peer 和限速规则，供 user 命令和 sync 子命令共用。
func syncServerState(cfg *config.ServerConfig) error {
	if !allUsersHavePeers(cfg.Users) {
		fmt.Fprintln(os.Stderr, "warning: some users have no WireGuard peer info; run 'wgt-server user migrate'. Existing peers are left untouched until then.")
	}

	if err := syncWireGuard(cfg); err != nil {
		return fmt.Errorf("sync wireguard peers: %w", err)
	}

	if err := syncLimits(cfg); err != nil {
		return fmt.Errorf("sync bandwidth limits: %w", err)
	}

	return nil
}

func allUsersHavePeers(users []config.UserConfig) bool {
	for _, user := range users {
		if !user.HasPeer() {
			return false
		}
	}

	return true
}

// formatBytes 用 1024 进制显示字节数。
func formatBytes(bytes uint64) string {
	units := []string{"B", "KiB", "MiB", "GiB", "TiB"}
	value := float64(bytes)
	unit := 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}

	if unit == 0 {
		return fmt.Sprintf("%d B", bytes)
	}

	return fmt.Sprintf("%.1f %s", value, units[unit])
}
