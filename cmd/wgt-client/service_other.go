//go:build !windows

package main

import (
	"context"
	"os/signal"
	"syscall"
)

// configDir 只允许 root 读写，里面的服务器配置有 WG 私钥和认证密钥。
const configDir = "/etc/wgt"

// runService 在前台运行守护进程，由 systemd / launchd 负责拉起和重启；收到 SIGTERM 时断开隧道再退出。
func runService(options serviceOptions) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	return serveDaemon(ctx, options)
}
