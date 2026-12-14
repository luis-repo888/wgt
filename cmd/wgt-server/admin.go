package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"time"
)

const (
	// defaultAdminSocket 位于 systemd 为 wgt-server 创建的 RuntimeDirectory 里；测试时用 WGT_ADMIN_SOCKET 覆盖。
	defaultAdminSocket = "/run/wgt-server/admin.sock"
	adminSocketEnv     = "WGT_ADMIN_SOCKET"

	adminDirMode    = 0o700
	adminSocketMode = 0o600

	adminRequestTimeout = 10 * time.Second
	maxAdminRequestSize = 64 << 10
)

// AdminCommand 是管理 socket 支持的命令。
type AdminCommand string

const (
	AdminStats  AdminCommand = "stats"
	AdminReload AdminCommand = "reload"
)

// AdminRequest 是一行 JSON 请求。
type AdminRequest struct {
	Command AdminCommand `json:"command"`
}

// AdminResponse 是一行 JSON 响应；Error 非空表示命令失败。
type AdminResponse struct {
	Users []UserStats `json:"users,omitempty"`
	Error string      `json:"error,omitempty"`
}

// adminHandler 由 serve 提供：stats 读会话登记表，reload 重新加载 server.json。
type adminHandler func(req AdminRequest) AdminResponse

func adminSocketPath() string {
	if path := os.Getenv(adminSocketEnv); path != "" {
		return path
	}

	return defaultAdminSocket
}

// listenAdmin 在管理 socket 上监听，只允许 root 访问：统计里有用户的来源 IP。
func listenAdmin() (net.Listener, error) {
	path := adminSocketPath()
	if err := os.MkdirAll(filepath.Dir(path), adminDirMode); err != nil {
		return nil, err
	}

	// 上次异常退出留下的 socket 文件会让 Listen 失败。
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}

	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}

	if err := os.Chmod(path, adminSocketMode); err != nil {
		ln.Close()
		return nil, err
	}

	return ln, nil
}

// serveAdmin 处理管理请求直到 ctx 结束；每个连接一条请求。
func serveAdmin(ctx context.Context, ln net.Listener, handle adminHandler) {
	go func() {
		<-ctx.Done()
		ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("admin socket accept failed", "error", err)
			}
			return
		}

		go serveAdminConn(conn, handle)
	}
}

func serveAdminConn(conn net.Conn, handle adminHandler) {
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(adminRequestTimeout))

	var req AdminRequest
	if err := json.NewDecoder(io.LimitReader(conn, maxAdminRequestSize)).Decode(&req); err != nil {
		slog.Warn("admin: bad request", "error", err)
		return
	}

	if err := json.NewEncoder(conn).Encode(handle(req)); err != nil {
		slog.Warn("admin: write response failed", "error", err)
	}
}

// callAdmin 向运行中的 wgt-server 发送一条管理请求。
func callAdmin(ctx context.Context, req AdminRequest) (AdminResponse, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", adminSocketPath())
	if err != nil {
		return AdminResponse{}, err
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return AdminResponse{}, err
	}

	var resp AdminResponse
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return AdminResponse{}, err
	}

	return resp, nil
}
