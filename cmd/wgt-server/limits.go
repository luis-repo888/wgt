package main

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"

	"wgt/internal/config"
)

// 限速用 Linux tc 实现（对比实验见计划）：下行在 wg0 出方向按目的 IP 分类，
// 上行把 wg0 入方向的流量转到 IFB 网卡后按源 IP 分类；每个分类是一个 HTB 限速类，下面接 fq_codel。
// HTB 和 fq_codel 能排队整形而不是直接丢包，满载时其他连接（SSH、网页）的延迟基本不变。
const (
	// htbMajor 是 wg0 和 IFB 上根 HTB 队列的句柄主号。
	htbMajor = "1"

	// limitFilterPrio 是限速过滤器的优先级，删除时要用同样的值定位。
	limitFilterPrio = "10"

	// ifbSuffix 拼在 WireGuard 网卡名后面作为 IFB 网卡名；网卡名最长 15 个字符。
	ifbSuffix       = "-ifb"
	maxIfaceNameLen = 15
	fallbackIFBName = "wgt-ifb"

	// ifbModulePath 存在说明 ifb 模块已加载；手动加载时指定 numifbs=0，避免在宿主机上多出 ifb0、ifb1。
	ifbModulePath = "/sys/module/ifb"
)

// userLimit 是一个用户在 tc 里的限速分类：minor 由隧道 IP 在网段内的序号得出，同时用作分类号和过滤器句柄。
type userLimit struct {
	minor uint16
	addr  string
	mbps  int
}

// syncLimits 按 server.json 在 wg0（下行）和它的 IFB 网卡（上行）上增删改 HTB 分类。
// 没有任何用户需要限速时，删掉全部限速规则，流量不经过额外的队列。
func syncLimits(cfg *config.ServerConfig) error {
	desired, err := desiredLimits(cfg)
	if err != nil {
		return err
	}

	device := cfg.WireGuardInterface
	ifb := ifbName(device)

	if len(desired) == 0 {
		removeLimitSetup(device, ifb)
		return nil
	}

	if err := ensureIFB(ifb); err != nil {
		return err
	}

	setup, err := limitSetupCommands(device, ifb)
	if err != nil {
		return err
	}

	currentDown, err := classMinors(device)
	if err != nil {
		return err
	}

	currentUp, err := classMinors(ifb)
	if err != nil {
		return err
	}

	creates, deletes := planLimitCommands(device, "dst_ip", currentDown, desired)
	upCreates, upDeletes := planLimitCommands(ifb, "src_ip", currentUp, desired)

	if err := runTCBatch(append(setup, append(creates, upCreates...)...), false); err != nil {
		return err
	}

	// 删除时过滤器可能已经不在（比如被手工删过），这一步出错不影响结果，只记录。
	if err := runTCBatch(append(deletes, upDeletes...), true); err != nil {
		fmt.Fprintln(os.Stderr, "warning: removing stale limit rules:", err)
	}

	return nil
}

// desiredLimits 列出需要限速的用户，按 minor 排序；不限速的用户不建分类。
func desiredLimits(cfg *config.ServerConfig) ([]userLimit, error) {
	var limits []userLimit
	for _, user := range cfg.Users {
		mbps := user.EffectiveLimitMbps(cfg.DefaultLimitMbps)
		if mbps <= 0 || !user.HasPeer() {
			continue
		}

		if !cfg.TunnelCIDR.IsValid() {
			return nil, errors.New("tunnel_cidr is required for bandwidth limits: run 'wgt-server user migrate' first")
		}

		minor, err := addressMinor(cfg, user)
		if err != nil {
			return nil, err
		}

		limits = append(limits, userLimit{minor: minor, addr: user.Address.Addr().String(), mbps: mbps})
	}

	sort.Slice(limits, func(i, j int) bool { return limits[i].minor < limits[j].minor })
	return limits, nil
}

// addressMinor 返回用户地址在隧道网段内的序号，作为 tc 分类号（16 位，0 不可用）。
func addressMinor(cfg *config.ServerConfig, user config.UserConfig) (uint16, error) {
	network := binary.BigEndian.Uint32(cfg.TunnelCIDR.Masked().Addr().AsSlice())
	host := binary.BigEndian.Uint32(user.Address.Addr().AsSlice())
	offset := host - network

	if offset == 0 || offset > 0xffff {
		return 0, fmt.Errorf("user %s: address %s cannot be mapped to a tc class (tunnel_cidr must be /16 or smaller)",
			user.ID, user.Address.Addr())
	}

	return uint16(offset), nil
}

// planLimitCommands 生成 tc -batch 命令：creates 建立或更新需要的分类，deletes 删掉多余的。
// replace 写法可以重复执行，已经存在的分类只会被改成新的速率，不影响其中正在排队的连接。
func planLimitCommands(device string, matchKey string, current []uint16, desired []userLimit) ([]string, []string) {
	var creates []string
	wanted := make(map[uint16]bool)

	for _, limit := range desired {
		wanted[limit.minor] = true
		classID := fmt.Sprintf("%s:%x", htbMajor, limit.minor)
		rate := fmt.Sprintf("%dmbit", limit.mbps)

		creates = append(creates,
			fmt.Sprintf("class replace dev %s parent %s: classid %s htb rate %s ceil %s", device, htbMajor, classID, rate, rate),
			fmt.Sprintf("qdisc replace dev %s parent %s fq_codel", device, classID),
			fmt.Sprintf("filter replace dev %s parent %s: protocol ip prio %s handle 0x%x flower %s %s classid %s",
				device, htbMajor, limitFilterPrio, limit.minor, matchKey, limit.addr, classID),
		)
	}

	var deletes []string
	for _, minor := range current {
		if wanted[minor] {
			continue
		}

		deletes = append(deletes,
			fmt.Sprintf("filter del dev %s parent %s: protocol ip prio %s handle 0x%x flower", device, htbMajor, limitFilterPrio, minor),
			fmt.Sprintf("class del dev %s classid %s:%x", device, htbMajor, minor),
		)
	}

	return creates, deletes
}

// limitSetupCommands 返回还缺少的根队列和入方向重定向；已经存在的不重建，避免清空已有分类。
func limitSetupCommands(device string, ifb string) ([]string, error) {
	var commands []string

	for _, dev := range []string{device, ifb} {
		hasRoot, err := hasRootHTB(dev)
		if err != nil {
			return nil, err
		}
		if !hasRoot {
			commands = append(commands, fmt.Sprintf("qdisc replace dev %s root handle %s: htb", dev, htbMajor))
		}
	}

	hasIngress, err := hasIngressQdisc(device)
	if err != nil {
		return nil, err
	}
	if !hasIngress {
		commands = append(commands, fmt.Sprintf("qdisc add dev %s handle ffff: ingress", device))
	}

	// 入方向的全部流量转给 IFB 网卡，在那里按源 IP 限速。
	// 带 mirred 动作的 filter replace 重复执行会报 File exists，所以已存在时不再下发。
	hasRedirect := false
	if hasIngress {
		hasRedirect, err = hasIngressRedirect(device, ifb)
		if err != nil {
			return nil, err
		}
	}
	if !hasRedirect {
		commands = append(commands, fmt.Sprintf(
			"filter add dev %s parent ffff: protocol all prio 1 handle 1 matchall action mirred egress redirect dev %s", device, ifb))
	}

	return commands, nil
}

// hasIngressRedirect 判断入方向是否已经有转给 IFB 网卡的规则。
func hasIngressRedirect(device string, ifb string) (bool, error) {
	output, err := exec.Command("tc", "filter", "show", "dev", device, "parent", "ffff:").Output()
	if err != nil {
		return false, fmt.Errorf("tc filter show dev %s: %w", device, err)
	}

	return strings.Contains(string(output), "Redirect to device "+ifb+")"), nil
}

// removeLimitSetup 删除 wg0 上的限速队列和 IFB 网卡；本来就不存在时忽略错误。
func removeLimitSetup(device string, ifb string) {
	_ = exec.Command("tc", "qdisc", "del", "dev", device, "root").Run()
	_ = exec.Command("tc", "qdisc", "del", "dev", device, "ingress").Run()
	_ = exec.Command("ip", "link", "del", ifb).Run()
}

// ensureIFB 创建并启用 IFB 网卡。
func ensureIFB(ifb string) error {
	if err := exec.Command("ip", "link", "show", ifb).Run(); err == nil {
		return runCommand("ip", "link", "set", ifb, "up")
	}

	if _, err := os.Stat(ifbModulePath); errors.Is(err, os.ErrNotExist) {
		if err := runCommand("modprobe", "ifb", "numifbs=0"); err != nil {
			return err
		}
	}

	if err := runCommand("ip", "link", "add", ifb, "type", "ifb"); err != nil {
		return err
	}

	return runCommand("ip", "link", "set", ifb, "up")
}

func ifbName(device string) string {
	name := device + ifbSuffix
	if len(name) > maxIfaceNameLen {
		return fallbackIFBName
	}

	return name
}

// tcQdisc 是 tc -j qdisc show 输出中用到的字段。
type tcQdisc struct {
	Kind   string `json:"kind"`
	Handle string `json:"handle"`
	Root   bool   `json:"root"`
}

func hasRootHTB(device string) (bool, error) {
	qdiscs, err := listQdiscs(device)
	if err != nil {
		return false, err
	}

	for _, qdisc := range qdiscs {
		if qdisc.Root && qdisc.Kind == "htb" && qdisc.Handle == htbMajor+":" {
			return true, nil
		}
	}

	return false, nil
}

func hasIngressQdisc(device string) (bool, error) {
	qdiscs, err := listQdiscs(device)
	if err != nil {
		return false, err
	}

	for _, qdisc := range qdiscs {
		if qdisc.Kind == "ingress" {
			return true, nil
		}
	}

	return false, nil
}

func listQdiscs(device string) ([]tcQdisc, error) {
	output, err := exec.Command("tc", "-j", "qdisc", "show", "dev", device).Output()
	if err != nil {
		return nil, fmt.Errorf("tc qdisc show dev %s: %w", device, err)
	}

	var qdiscs []tcQdisc
	if err := json.Unmarshal(output, &qdiscs); err != nil {
		return nil, fmt.Errorf("parse tc qdisc output: %w", err)
	}

	return qdiscs, nil
}

// classMinors 返回设备上根 HTB 下所有限速分类的 minor。
func classMinors(device string) ([]uint16, error) {
	output, err := exec.Command("tc", "class", "show", "dev", device).Output()
	if err != nil {
		return nil, fmt.Errorf("tc class show dev %s: %w", device, err)
	}

	return parseClassMinors(string(output)), nil
}

// parseClassMinors 从 tc class show 的文本输出里取出 "class htb 1:<minor> ..." 的分类号。
// 不用 tc -j：iproute2 6.1 等版本对 htb 分类不输出 JSON。
func parseClassMinors(output string) []uint16 {
	var minors []uint16
	for _, line := range strings.Split(output, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != "class" || fields[1] != "htb" {
			continue
		}

		major, minor, found := strings.Cut(fields[2], ":")
		if !found || major != htbMajor {
			continue
		}

		value, err := strconv.ParseUint(minor, 16, 16)
		if err != nil || value == 0 {
			continue
		}
		minors = append(minors, uint16(value))
	}

	return minors
}

// runTCBatch 把命令一次性交给 tc -batch；force 为 true 时遇到错误继续执行后面的命令。
func runTCBatch(commands []string, force bool) error {
	if len(commands) == 0 {
		return nil
	}

	args := []string{"-batch", "-"}
	if force {
		args = append([]string{"-force"}, args...)
	}

	cmd := exec.Command("tc", args...)
	cmd.Stdin = strings.NewReader(strings.Join(commands, "\n") + "\n")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("tc -batch: %w: %s", err, strings.TrimSpace(string(output)))
	}

	return nil
}

func runCommand(name string, args ...string) error {
	output, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}

	return nil
}
