//go:build !windows

package ipc

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
)

const (
	socketDirMode  = 0o755
	socketModeRoot = 0o600

	// socketModeGroup 允许指定用户组（不只是 root）控制 VPN，例如 macOS 的 GUI 以普通管理员身份运行。
	socketModeGroup = 0o660
)

// SocketPath 是控制 socket 的位置，可以用环境变量覆盖，便于在测试里并行运行多个守护进程。
var SocketPath = envOrDefault("WGT_CONTROL_SOCKET", "/var/run/wgt/control.sock")

// controlGroup 是允许访问控制 socket 的用户组：macOS 上是 admin（GUI 用户通常属于此组），
// Linux 上是安装包创建的 wgt 组；组不存在时只允许 root。
func controlGroup() string {
	if runtime.GOOS == "darwin" {
		return "admin"
	}

	return "wgt"
}

// Listen 创建控制用的 unix socket，并设置属主和权限。
func Listen() (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(SocketPath), socketDirMode); err != nil {
		return nil, err
	}

	// 上次异常退出可能留下 socket 文件，先删掉才能重新监听。
	if err := os.Remove(SocketPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}

	ln, err := net.Listen("unix", SocketPath)
	if err != nil {
		return nil, err
	}

	if err := restrictSocket(SocketPath); err != nil {
		ln.Close()
		return nil, err
	}

	return ln, nil
}

func restrictSocket(path string) error {
	group, err := user.LookupGroup(controlGroup())
	if err != nil {
		return os.Chmod(path, socketModeRoot)
	}

	gid, err := strconv.Atoi(group.Gid)
	if err != nil {
		return os.Chmod(path, socketModeRoot)
	}

	if err := os.Chown(path, 0, gid); err != nil {
		return err
	}

	return os.Chmod(path, socketModeGroup)
}

// dial 连接守护进程的控制 socket。
func dial(ctx context.Context) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", SocketPath)
}

func envOrDefault(name string, fallback string) string {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}

	return value
}
