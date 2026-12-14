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

var errUsage = errors.New("usage: wgt-server version | run [-config path] | add-peer [-config path] -address <ip/prefix> [-out file] <user-id>")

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
	case "add-peer":
		return addPeer(args[1:])
	default:
		return errUsage
	}
}

// serve 加载配置，在回环地址上启动 HTTP 服务，等待 nginx 转发的 WebSocket 请求。
// SIGHUP 重新加载用户列表（add-peer 之后使用），不影响已建立的连接。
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
		now:           time.Now,
	}
	window := time.Duration(cfg.TokenWindowSeconds) * time.Second
	b.verifier.Store(auth.NewVerifier(secrets, window))

	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           b,
		ReadHeaderTimeout: readHeaderTimeout,
	}

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.ListenAndServe()
	}()
	slog.Info("wgt-server listening", "addr", cfg.ListenAddr, "users", len(cfg.Users))

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

	for {
		select {
		case err := <-serveErr:
			return err
		case sig := <-signals:
			if sig == syscall.SIGHUP {
				reloadUsers(b, *configPath)
				continue
			}

			ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
			defer cancel()
			return server.Shutdown(ctx)
		}
	}
}

// reloadUsers 只替换用户表；配置有误时保留旧的，避免一次手误把所有人挡在外面。
func reloadUsers(b *bridge, configPath string) {
	cfg, err := config.LoadServer(configPath)
	if err != nil {
		slog.Error("reload failed, keeping old users", "error", err)
		return
	}

	secrets, err := cfg.UserSecrets()
	if err != nil {
		slog.Error("reload failed, keeping old users", "error", err)
		return
	}

	b.verifier.Store(b.verifier.Load().WithSecrets(secrets))
	slog.Info("users reloaded", "users", len(cfg.Users))
}
