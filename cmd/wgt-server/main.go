// wgt-server 运行在 nginx 之后，把通过认证的 WebSocket 连接桥接到本机内核 WireGuard。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"wgt/internal/auth"
	"wgt/internal/config"
)

const (
	defaultConfigPath = "/etc/wgt/server.json"

	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 5 * time.Second
)

var errUsage = errors.New(`usage:
  wgt-server version
  wgt-server run [-config path]
  wgt-server sync [-config path]
  wgt-server top [-interval 1s] [-count n]
  wgt-server user add|del|limit|list|migrate ...  (run 'wgt-server user' for details)`)

// version 由构建时的 -ldflags "-X main.version=..." 写入。
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "wgt-server:", err)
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
		return serve(args[1:])
	case "sync":
		return syncCommand(args[1:])
	case "top":
		return runTop(args[1:])
	case "user":
		return runUserCommand(args[1:])
	default:
		return errUsage
	}
}

// serve 加载配置，在回环地址上启动 HTTP 服务，等待 nginx 转发的 WebSocket 请求。
// SIGHUP 或管理 socket 的 reload 重新加载用户列表：新用户立即可用，被删除的用户立即断开。
func serve(args []string) error {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	configPath := flags.String("config", defaultConfigPath, "server config file")
	if err := flags.Parse(args); err != nil {
		return err
	}

	cfg, err := config.LoadServer(*configPath)
	if err != nil {
		return err
	}

	secrets, err := cfg.UserSecrets()
	if err != nil {
		return err
	}

	b := &bridge{
		path:          cfg.Path,
		wireGuardAddr: netip.MustParseAddrPort(cfg.WireGuardAddr),
		registry:      newSessionRegistry(),
		now:           time.Now,
	}
	window := time.Duration(cfg.TokenWindowSeconds) * time.Second
	b.verifier.Store(auth.NewVerifier(secrets, window))

	r := &reloader{bridge: b, configPath: *configPath}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 管理 socket 起不来时 VPN 照常工作，只是 top / user 命令拿不到实时数据。
	adminListener, err := listenAdmin()
	if err != nil {
		slog.Error("admin socket unavailable, top and live user stats disabled", "error", err)
	} else {
		go serveAdmin(ctx, adminListener, r.handleAdmin)
	}

	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           b,
		ReadHeaderTimeout: readHeaderTimeout,
	}

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.ListenAndServe()
	}()
	slog.Info("wgt-server listening", "addr", cfg.ListenAddr, "users", len(cfg.Users), "version", version)

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	for {
		select {
		case err := <-serveErr:
			return err
		case sig := <-signals:
			if sig == syscall.SIGHUP {
				if err := r.reload(); err != nil {
					slog.Error("reload failed, keeping old users", "error", err)
				}
				continue
			}

			shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownTimeout)
			defer shutdownCancel()
			return server.Shutdown(shutdownCtx)
		}
	}
}

// reloader 串行处理 SIGHUP 和管理 socket 发来的重新加载。
type reloader struct {
	mu         sync.Mutex
	bridge     *bridge
	configPath string
}

// reload 替换用户表并断开已删除用户的连接；配置有误时保留旧的，避免一次手误把所有人挡在外面。
func (r *reloader) reload() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	cfg, err := config.LoadServer(r.configPath)
	if err != nil {
		return err
	}

	secrets, err := cfg.UserSecrets()
	if err != nil {
		return err
	}

	// 先换用户表再踢人：被踢的客户端立即重连时，认证已经会失败。
	r.bridge.verifier.Store(r.bridge.verifier.Load().WithSecrets(secrets))

	validUsers := make(map[string]bool, len(cfg.Users))
	for _, user := range cfg.Users {
		validUsers[user.ID] = true
	}
	kicked := r.bridge.registry.kickRemovedUsers(validUsers)

	slog.Info("users reloaded", "users", len(cfg.Users), "kicked_sessions", kicked)
	return nil
}

func (r *reloader) handleAdmin(req AdminRequest) AdminResponse {
	switch req.Command {
	case AdminStats:
		return AdminResponse{Users: r.bridge.registry.snapshot()}
	case AdminReload:
		if err := r.reload(); err != nil {
			return AdminResponse{Error: err.Error()}
		}
		return AdminResponse{}
	default:
		return AdminResponse{Error: fmt.Sprintf("unknown command %q", req.Command)}
	}
}

// syncCommand 按 server.json 同步 WireGuard peer 和限速规则；systemd 在启动 wgt-server 前以 root 执行。
func syncCommand(args []string) error {
	flags := flag.NewFlagSet("sync", flag.ContinueOnError)
	configPath := flags.String("config", defaultConfigPath, "server config file")
	if err := flags.Parse(args); err != nil {
		return err
	}

	cfg, err := config.LoadServer(*configPath)
	if err != nil {
		return err
	}

	return syncServerState(cfg)
}
