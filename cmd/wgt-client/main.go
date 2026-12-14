// wgt-client 是客户端守护进程，以系统服务运行（systemd / Windows 服务 / launchd）；
// 同一个二进制也提供 connect/disconnect/status/import 子命令，通过 IPC 控制守护进程。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"os"
	"time"

	"wgt/internal/ipc"
	"wgt/internal/logfile"
)

const (
	cliTimeout = 90 * time.Second

	// maxLogBytes 是 -log 日志文件的轮转阈值，磁盘占用上限约为它的两倍。
	maxLogBytes = 10 << 20
)

var errUsage = errors.New("usage: wgt-client version | run [-config path] [-connect] [-log path] | connect | disconnect | status | import <file>")

// serviceOptions 是 run 子命令的参数。
type serviceOptions struct {
	configPath     string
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
		return callDaemon(ipc.Request{Command: ipc.CommandConnect})
	case "disconnect":
		return callDaemon(ipc.Request{Command: ipc.CommandDisconnect})
	case "status":
		return callDaemon(ipc.Request{Command: ipc.CommandStatus})
	case "import":
		return importConfig(args[1:])
	default:
		return errUsage
	}
}

func parseServiceOptions(args []string) (serviceOptions, error) {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	configPathFlag := flags.String("config", configPath, "client config file")
	connectOnStart := flags.Bool("connect", false, "connect immediately when the service starts")
	logPath := flags.String("log", "", "write logs to this file with size-based rotation")
	if err := flags.Parse(args); err != nil {
		return serviceOptions{}, err
	}

	return serviceOptions{
		configPath:     *configPathFlag,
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
	d := newDaemon(options.configPath)

	ln, err := ipc.Listen()
	if err != nil {
		return fmt.Errorf("listen control socket: %w", err)
	}

	go d.watchdog(ctx)

	if options.connectOnStart {
		// 开机时网络可能还没就绪，失败后由 watchdog 继续重试。
		if err := d.connect(ctx); err != nil {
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
	ctx, cancel := context.WithTimeout(context.Background(), cliTimeout)
	defer cancel()

	resp, err := ipc.Call(ctx, req)
	if err != nil {
		return err
	}

	printStatus(resp.Status)

	if resp.Error != "" {
		return errors.New(resp.Error)
	}

	return nil
}

func printStatus(status ipc.Status) {
	fmt.Printf("state:          %s\n", status.State)
	if status.ServerURL != "" {
		fmt.Printf("server:         %s\n", status.ServerURL)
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

// importConfig 读取本地配置文件，交给守护进程校验并保存。
func importConfig(args []string) error {
	if len(args) != 1 {
		return errUsage
	}

	raw, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}

	return callDaemon(ipc.Request{Command: ipc.CommandImportConfig, Config: raw})
}
