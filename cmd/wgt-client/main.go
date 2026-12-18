// wgt-client 是客户端守护进程，以系统服务运行（systemd / Windows 服务 / launchd）；
// 同一个二进制也提供 connect/disconnect/status/list/import/remove 子命令，通过 IPC 控制守护进程。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"wgt/internal/ipc"
	"wgt/internal/logfile"
	"wgt/internal/netcfg"
)

const (
	cliTimeout = 90 * time.Second

	// maxLogBytes 是 -log 日志文件的轮转阈值，磁盘占用上限约为它的两倍。
	maxLogBytes = 10 << 20
)

var errUsage = errors.New(`usage:
  wgt-client version
  wgt-client run [-config-dir dir] [-connect] [-log path]
  wgt-client import [-name name] <file>   import a server config (name defaults to its domain)
  wgt-client list                         list imported servers
  wgt-client connect [name]               connect to a server (default: the last one)
  wgt-client disconnect
  wgt-client status
  wgt-client remove <name>`)

// serviceOptions 是 run 子命令的参数。
type serviceOptions struct {
	configDir      string
	connectOnStart bool

	// logPath 为空时日志写 stderr，交给 systemd / launchd 收集。
	logPath string
}

// version 由构建时的 -ldflags "-X main.version=..." 写入。
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "wgt-client:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errUsage
	}

	switch args[0] {
	case "version":
		fmt.Println(version)
		return nil
	case "run":
		options, err := parseServiceOptions(args[1:])
		if err != nil {
			return err
		}
		if err := redirectLogToFile(options.logPath); err != nil {
			return err
		}
		return runService(options)
	case "connect":
		return connectServer(args[1:])
	case "disconnect":
		return callDaemon(ipc.Request{Command: ipc.CommandDisconnect})
	case "status":
		return callDaemon(ipc.Request{Command: ipc.CommandStatus})
	case "list":
		return listServers(args[1:])
	case "import":
		return importConfig(args[1:])
	case "remove":
		return removeServer(args[1:])
	default:
		return errUsage
	}
}

func parseServiceOptions(args []string) (serviceOptions, error) {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	configDirFlag := flags.String("config-dir", configDir, "directory holding the server configs")
	connectOnStart := flags.Bool("connect", false, "connect immediately when the service starts")
	logPath := flags.String("log", "", "write logs to this file with size-based rotation")
	if err := flags.Parse(args); err != nil {
		return serviceOptions{}, err
	}

	return serviceOptions{
		configDir:      *configDirFlag,
		connectOnStart: *connectOnStart,
		logPath:        *logPath,
	}, nil
}

// redirectLogToFile 把 log 和 slog 的默认输出切到可轮转的日志文件；path 为空时保持 stderr。
func redirectLogToFile(path string) error {
	if path == "" {
		return nil
	}

	writer, err := logfile.Open(path, maxLogBytes)
	if err != nil {
		return fmt.Errorf("open log file: %w", err)
	}

	log.SetOutput(writer)
	return nil
}

// serveDaemon 是各平台服务入口共用的主体：监听 IPC、运行 watchdog，直到 ctx 结束后清理隧道。
func serveDaemon(ctx context.Context, options serviceOptions) error {
	d := newDaemon(options.configDir)

	// 迁移失败不阻止启动：用户可以重新导入配置。
	if err := d.store.migrateLegacy(); err != nil {
		slog.Warn("migrate legacy client config failed", "error", err)
	}

	// 上次异常退出可能留下 DNS 配置，监听之前先清掉，这时还没有任何隧道。
	netcfg.CleanupStale()

	ln, err := ipc.Listen()
	if err != nil {
		return fmt.Errorf("listen control socket: %w", err)
	}

	go d.watchdog(ctx)

	if options.connectOnStart {
		// 开机时网络可能还没就绪，失败后由 watchdog 继续重试。
		if err := d.connect(ctx, ""); err != nil {
			slog.Warn("initial connect failed, will retry", "error", err)
		}
	}

	slog.Info("wgt-client service started")
	err = ipc.Serve(ctx, ln, d.handle)

	d.shutdown()
	slog.Info("wgt-client service stopped")

	return err
}

// callDaemon 发送一条控制命令并打印返回的状态。
func callDaemon(req ipc.Request) error {
	status, err := sendRequest(req)
	if err != nil && status == nil {
		return err
	}

	printStatus(*status)
	return err
}

// sendRequest 发送一条控制命令；守护进程返回错误时同时返回状态和错误。
func sendRequest(req ipc.Request) (*ipc.Status, error) {
	ctx, cancel := context.WithTimeout(context.Background(), cliTimeout)
	defer cancel()

	resp, err := ipc.Call(ctx, req)
	if err != nil {
		return nil, err
	}

	if resp.Error != "" {
		return &resp.Status, errors.New(resp.Error)
	}

	return &resp.Status, nil
}

func printStatus(status ipc.Status) {
	fmt.Printf("state:          %s\n", status.State)
	if status.Server != "" {
		fmt.Printf("server:         %s\n", status.Server)
	}

	if status.ServerURL != "" {
		fmt.Printf("url:            %s\n", status.ServerURL)
		fmt.Printf("addresses:      %v\n", status.Addresses)
		fmt.Printf("rx/tx bytes:    %d / %d\n", status.RxBytes, status.TxBytes)
	}

	if !status.LastHandshake.IsZero() {
		fmt.Printf("last handshake: %s ago\n", time.Since(status.LastHandshake).Round(time.Second))
	}

	if status.Error != "" {
		fmt.Printf("error:          %s\n", status.Error)
	}
}

// connectServer 连接指定服务器，不带参数时连接上次的服务器。
func connectServer(args []string) error {
	if len(args) > 1 {
		return errUsage
	}

	req := ipc.Request{Command: ipc.CommandConnect}
	if len(args) == 1 {
		req.Server = args[0]
	}

	return callDaemon(req)
}

// importConfig 读取本地配置文件，交给守护进程校验并保存为一台服务器。
func importConfig(args []string) error {
	flags := flag.NewFlagSet("import", flag.ContinueOnError)
	name := flags.String("name", "", "server name (default: the domain in the config)")
	if err := flags.Parse(args); err != nil {
		return err
	}

	if flags.NArg() != 1 {
		return errUsage
	}

	raw, err := os.ReadFile(flags.Arg(0))
	if err != nil {
		return err
	}

	return callDaemon(ipc.Request{Command: ipc.CommandImportConfig, Server: *name, Config: raw})
}

// listServers 列出已导入的服务器，标出当前（或下次默认连接的）那台。
func listServers(args []string) error {
	if len(args) != 0 {
		return errUsage
	}

	status, err := sendRequest(ipc.Request{Command: ipc.CommandStatus})
	if err != nil {
		return err
	}

	fmt.Print(formatServerList(*status))
	return nil
}

// formatServerList 每行一台服务器：默认服务器前加 "*"，配置损坏的显示错误。
func formatServerList(status ipc.Status) string {
	if len(status.Servers) == 0 {
		return "no servers imported; run 'wgt-client import <file>'\n"
	}

	var raw strings.Builder
	raw.WriteString("\tNAME\tURL\n")
	for _, server := range status.Servers {
		marker := ""
		if server.Name == status.Server {
			marker = "*"
		}

		detail := server.ServerURL
		if server.Error != "" {
			detail = "invalid config: " + server.Error
		}

		fmt.Fprintf(&raw, "%s\t%s\t%s\n", marker, server.Name, detail)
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

// removeServer 删除一台服务器，正在连接的话守护进程会先断开。
func removeServer(args []string) error {
	if len(args) != 1 {
		return errUsage
	}

	return callDaemon(ipc.Request{Command: ipc.CommandRemoveServer, Server: args[0]})
}
