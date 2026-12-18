// Package ipc 定义 GUI/CLI 与客户端守护进程之间的本地控制协议：
// 每个连接发送一行 JSON 请求，收到一行 JSON 响应，然后关闭。
package ipc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"time"
)

const (
	// requestTimeout 要覆盖一次完整的 connect（建 TUN、拨号、配路由）。
	requestTimeout = 60 * time.Second

	// maxRequestSize 限制单条请求大小；配置文件只有几 KB。
	maxRequestSize = 1 << 20
)

// Command 是控制命令。
type Command string

const (
	CommandConnect      Command = "connect"
	CommandDisconnect   Command = "disconnect"
	CommandStatus       Command = "status"
	CommandImportConfig Command = "import_config"
	CommandRemoveServer Command = "remove_server"
	CommandUpdateServer Command = "update_server"
)

// State 是隧道状态，GUI 按它展示加载/成功/错误。
type State string

const (
	StateDisconnected State = "disconnected"
	StateConnecting   State = "connecting"
	StateConnected    State = "connected"
	StateError        State = "error"
)

// Request 是一次控制请求。
type Request struct {
	Command Command `json:"command"`

	// Server 是服务器名：connect 时为空表示上次连接的服务器；import_config 时为空表示用域名命名。
	Server string `json:"server,omitempty"`

	// Config 只在 import_config 时携带：GUI 以普通用户运行，由守护进程写入受保护目录。
	Config json.RawMessage `json:"config,omitempty"`

	// Edits 只在 update_server 时携带。
	Edits *ServerEdits `json:"edits,omitempty"`
}

// ServerEdits 是编辑服务器时可以修改的字段：名称和路由，都只在客户端本地生效。
// 密钥、本机地址、URL 和证书指纹必须与服务端一致，改了就连不上，所以不在这里。
type ServerEdits struct {
	Name       string   `json:"name"`
	AllowedIPs []string `json:"allowed_ips"`
}

// ServerSummary 是一台已导入的服务器。
type ServerSummary struct {
	Name      string `json:"name"`
	ServerURL string `json:"server_url,omitempty"`

	// 以下字段供 GUI 的编辑对话框预填；配置读不出来时为空。
	Addresses  []string `json:"addresses,omitempty"`
	AllowedIPs []string `json:"allowed_ips,omitempty"`

	// Error 非空表示这份配置读不出来，界面上仍然列出，方便用户删除。
	Error string `json:"error,omitempty"`
}

// Status 是隧道当前状态。
type Status struct {
	State     State  `json:"state"`
	Error     string `json:"error,omitempty"`
	HasConfig bool   `json:"has_config"`

	// Server 是当前连接或正在重试的服务器；未连接时是上次连接（下次默认连接）的服务器。
	Server  string          `json:"server,omitempty"`
	Servers []ServerSummary `json:"servers,omitempty"`

	ServerURL     string    `json:"server_url,omitempty"`
	Addresses     []string  `json:"addresses,omitempty"`
	RxBytes       uint64    `json:"rx_bytes"`
	TxBytes       uint64    `json:"tx_bytes"`
	LastHandshake time.Time `json:"last_handshake"`

	// Version 是守护进程的版本，GUI 用它提示界面与服务版本不一致；旧版守护进程不返回此字段。
	Version string `json:"version,omitempty"`
}

// Response 是控制请求的响应；Error 非空表示命令失败。
type Response struct {
	Status Status `json:"status"`
	Error  string `json:"error,omitempty"`
}

// HandleFunc 由守护进程实现，处理一条请求。
type HandleFunc func(ctx context.Context, req Request) Response

// Serve 在 ln 上接受连接，每个连接处理一条请求，直到 ctx 结束。
func Serve(ctx context.Context, ln net.Listener, handle HandleFunc) error {
	go func() {
		<-ctx.Done()
		ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}

		go serveConn(ctx, conn, handle)
	}
}

func serveConn(ctx context.Context, conn net.Conn, handle HandleFunc) {
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(requestTimeout))

	var req Request
	decoder := json.NewDecoder(io.LimitReader(conn, maxRequestSize))
	if err := decoder.Decode(&req); err != nil {
		slog.Warn("ipc: bad request", "error", err)
		return
	}

	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	resp := handle(ctx, req)
	if err := json.NewEncoder(conn).Encode(resp); err != nil {
		slog.Warn("ipc: write response failed", "error", err)
	}
}

// Call 连接守护进程，发送一条请求并等待响应。
func Call(ctx context.Context, req Request) (Response, error) {
	conn, err := dial(ctx)
	if err != nil {
		return Response{}, errors.Join(ErrDaemonUnavailable, err)
	}
	defer conn.Close()

	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(requestTimeout)
	}
	_ = conn.SetDeadline(deadline)

	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return Response{}, err
	}

	var resp Response
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&resp); err != nil {
		return Response{}, err
	}

	return resp, nil
}

// ErrDaemonUnavailable 表示守护进程没有运行或当前用户无权访问控制接口。
var ErrDaemonUnavailable = errors.New("wgt-client service is not running or access denied")
