package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"wgt/internal/config"
)

const (
	defaultTopInterval = time.Second

	// clearScreen 把光标移到左上角并清屏，实现原地刷新。
	clearScreen = "\033[H\033[2J"

	bitsPerByte = 8

	// unknownAddress 是 server.json 里找不到该用户（比如刚被删除）时 ADDRESS 列的显示。
	unknownAddress = "-"
)

// topRow 是 top 里一个在线用户的一行。
type topRow struct {
	id         string
	address    string
	remote     string
	connected  time.Duration
	downBps    float64
	upBps      float64
	downTotal  uint64
	upTotal    uint64
	extraConns int
}

// runTop 每隔 interval 查询一次统计，用前后两次的差值算出每个用户的速率并刷新屏幕。
// -count 大于 0 时刷新指定次数后退出，并且不清屏，便于脚本和测试读取。
func runTop(args []string) error {
	flags := flag.NewFlagSet("top", flag.ContinueOnError)
	configPath := flags.String("config", defaultConfigPath, "server config file")
	interval := flags.Duration("interval", defaultTopInterval, "refresh interval")
	count := flags.Int("count", 0, "number of refreshes before exiting, 0 = until interrupted")
	if err := flags.Parse(args); err != nil {
		return err
	}

	if *interval <= 0 {
		return errors.New("-interval must be positive")
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	prev, prevTime, err := fetchStats(ctx)
	if err != nil {
		return err
	}

	ticker := time.NewTicker(*interval)
	defer ticker.Stop()

	for refreshes := 0; *count == 0 || refreshes < *count; refreshes++ {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}

		cur, now, err := fetchStats(ctx)
		if err != nil {
			return err
		}

		// 每次刷新都重读：top 运行期间新增的用户也能显示地址，server.json 很小，开销可以忽略。
		addresses, err := loadUserAddresses(*configPath)
		if err != nil {
			return err
		}

		screen := renderTop(prev, cur, addresses, now.Sub(prevTime), now)
		if *count == 0 {
			screen = clearScreen + screen
		}
		fmt.Print(screen)

		prev, prevTime = cur, now
	}

	return nil
}

func fetchStats(ctx context.Context) ([]UserStats, time.Time, error) {
	callCtx, cancel := context.WithTimeout(ctx, adminCallTimeout)
	defer cancel()

	resp, err := callAdmin(callCtx, AdminRequest{Command: AdminStats})
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("query wgt-server (is it running? run as root): %w", err)
	}

	if resp.Error != "" {
		return nil, time.Time{}, errors.New(resp.Error)
	}

	return resp.Users, time.Now(), nil
}

// loadUserAddresses 读取 server.json，返回用户 ID 到隧道地址的映射。
func loadUserAddresses(path string) (map[string]string, error) {
	cfg, err := config.LoadServer(path)
	if err != nil {
		return nil, err
	}

	return userAddresses(cfg), nil
}

// userAddresses 只取地址部分（10.66.0.2），不带 /32，和 user list 的显示一致。
func userAddresses(cfg *config.ServerConfig) map[string]string {
	addresses := make(map[string]string, len(cfg.Users))
	for _, user := range cfg.Users {
		if user.Address.IsValid() {
			addresses[user.ID] = user.Address.Addr().String()
		}
	}

	return addresses
}

// renderTop 生成一屏 top 输出，只列在线用户，按当前总速率从高到低排序。
func renderTop(prev []UserStats, cur []UserStats, addresses map[string]string, interval time.Duration, now time.Time) string {
	rows := buildTopRows(prev, cur, addresses, interval, now)

	var out strings.Builder
	fmt.Fprintf(&out, "wgt-server top  %s  online users: %d\n\n", now.Format("2006-01-02 15:04:05"), len(rows))

	var raw strings.Builder
	raw.WriteString("USER\tADDRESS\tREMOTE\tCONNECTED\tDOWN\tUP\tDOWN TOTAL\tUP TOTAL\n")
	for _, row := range rows {
		remote := row.remote
		if row.extraConns > 0 {
			remote = fmt.Sprintf("%s (+%d)", remote, row.extraConns)
		}

		fmt.Fprintf(&raw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			row.id, row.address, remote, row.connected.Round(time.Second), formatRate(row.downBps), formatRate(row.upBps),
			formatBytes(row.downTotal), formatBytes(row.upTotal))
	}

	out.WriteString(alignColumns(raw.String()))
	return out.String()
}

// buildTopRows 计算每个在线用户的速率：DOWN 是发给客户端的（Tx），UP 是从客户端收到的（Rx）。
// 上一次没有这个用户，或者计数变小（wgt-server 重启过）时速率记为 0。
func buildTopRows(prev []UserStats, cur []UserStats, addresses map[string]string, interval time.Duration, now time.Time) []topRow {
	previous := make(map[string]UserStats, len(prev))
	for _, stats := range prev {
		previous[stats.ID] = stats
	}

	var rows []topRow
	for _, stats := range cur {
		if len(stats.Sessions) == 0 {
			continue
		}

		address, found := addresses[stats.ID]
		if !found {
			address = unknownAddress
		}

		row := topRow{
			id:         stats.ID,
			address:    address,
			remote:     stats.Sessions[0].Remote,
			connected:  now.Sub(stats.Sessions[0].Started),
			downTotal:  stats.TxBytes,
			upTotal:    stats.RxBytes,
			extraConns: len(stats.Sessions) - 1,
		}

		before, found := previous[stats.ID]
		if found && interval > 0 {
			row.downBps = byteRate(before.TxBytes, stats.TxBytes, interval)
			row.upBps = byteRate(before.RxBytes, stats.RxBytes, interval)
		}

		rows = append(rows, row)
	}

	sort.Slice(rows, func(i, j int) bool {
		left := rows[i].downBps + rows[i].upBps
		right := rows[j].downBps + rows[j].upBps
		if left != right {
			return left > right
		}
		return rows[i].id < rows[j].id
	})

	return rows
}

// byteRate 返回两次计数之间的比特率（bit/s）。
func byteRate(before uint64, after uint64, interval time.Duration) float64 {
	if after < before {
		return 0
	}

	return float64(after-before) * bitsPerByte / interval.Seconds()
}

// formatRate 用 1000 进制显示比特率，与限额的 Mbit/s 一致。
func formatRate(bps float64) string {
	switch {
	case bps >= 1e9:
		return fmt.Sprintf("%.1f Gbit/s", bps/1e9)
	case bps >= 1e6:
		return fmt.Sprintf("%.1f Mbit/s", bps/1e6)
	case bps >= 1e3:
		return fmt.Sprintf("%.1f kbit/s", bps/1e3)
	default:
		return fmt.Sprintf("%.0f bit/s", bps)
	}
}
