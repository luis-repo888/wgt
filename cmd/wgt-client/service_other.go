//go:build !windows

package main

import (
	"context"
	"os/signal"
	"syscall"
)

// configPath 只允许 root 读写，里面有 WG 私钥和认证密钥。
const configPath = "/etc/wgt/client.json"

// runService 在前台运行守护进程，由 systemd / launchd 负责拉起和重启；收到 SIGTERM 时断开隧道再退出。
func runService(options serviceOptions) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	return serveDaemon(ctx, options)
}
