//go:build windows

package ipc

import (
	"context"
	"net"

	"github.com/Microsoft/go-winio"
)

// pipeName 是控制用的 named pipe。
const pipeName = `\\.\pipe\wgt-control`

// pipeSecurity 只允许 SYSTEM、Administrators 和交互式登录用户（GUI 所在会话）访问，
// 网络登录和服务账户无法控制 VPN。
const pipeSecurity = "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GRGW;;;IU)"

// Listen 创建控制用的 named pipe。
func Listen() (net.Listener, error) {
	return winio.ListenPipe(pipeName, &winio.PipeConfig{
		SecurityDescriptor: pipeSecurity,
	})
}

// dial 连接守护进程的 named pipe。
func dial(ctx context.Context) (net.Conn, error) {
	return winio.DialPipeContext(ctx, pipeName)
}
