//go:build windows || darwin || guitest

package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"wgt/internal/ipc"
)

const (
	// quickCallTimeout 用于查询状态等轻量请求；connect 需要建网卡、拨号，单独给更长时间。
	quickCallTimeout   = 5 * time.Second
	connectCallTimeout = 60 * time.Second

	diagnosticsDefaultDir = "Desktop"
	diagnosticsFileMode   = 0o600
)

// AppInfo 是界面自身的信息，前端启动时读取一次。
type AppInfo struct {
	Version             string `json:"version"`
	SupportsDiagnostics bool   `json:"supports_diagnostics"`
	// Platform 是 runtime.GOOS，前端据此调整标题栏布局，并决定版本显示在主窗口还是关于面板里。
	Platform string `json:"platform"`
}

// VPNService 的导出方法由 Wails 绑定给前端，前端用 "main.VPNService.<方法名>" 调用。
// 所有方法只是转发给守护进程，GUI 本身不持有任何隧道状态。
type VPNService struct{}

// Status 查询当前状态，前端定时轮询。
func (s *VPNService) Status() (ipc.Status, error) {
	return callDaemon(ipc.Request{Command: ipc.CommandStatus}, quickCallTimeout)
}

// Connect 请求守护进程连接指定服务器；name 为空时连接上次的服务器，连着别的服务器时守护进程会先断开。
func (s *VPNService) Connect(name string) (ipc.Status, error) {
	return callDaemon(ipc.Request{Command: ipc.CommandConnect, Server: name}, connectCallTimeout)
}

// Disconnect 请求守护进程断开隧道。
func (s *VPNService) Disconnect() (ipc.Status, error) {
	return callDaemon(ipc.Request{Command: ipc.CommandDisconnect}, quickCallTimeout)
}

// ImportConfig 把用户选择的配置文件内容交给守护进程校验并保存为名为 name 的服务器，同名覆盖。
func (s *VPNService) ImportConfig(content string, name string) (ipc.Status, error) {
	if !json.Valid([]byte(content)) {
		return ipc.Status{}, errors.New("config file is not valid JSON")
	}

	return callDaemon(ipc.Request{
		Command: ipc.CommandImportConfig,
		Server:  name,
		Config:  json.RawMessage(content),
	}, quickCallTimeout)
}

// RemoveServer 删除一台服务器，正在连接的话守护进程会先断开。
func (s *VPNService) RemoveServer(name string) (ipc.Status, error) {
	return callDaemon(ipc.Request{Command: ipc.CommandRemoveServer, Server: name}, quickCallTimeout)
}

// UpdateServer 编辑服务器 name 的路由，可以同时改名。
// 正在使用的服务器会用新配置重连，所以超时按 connect 给。
func (s *VPNService) UpdateServer(name string, edits ipc.ServerEdits) (ipc.Status, error) {
	req := ipc.Request{Command: ipc.CommandUpdateServer, Server: name, Edits: &edits}
	return callDaemon(req, connectCallTimeout)
}

// AppInfo 返回界面版本、运行平台，以及当前平台是否支持导出诊断包。
func (s *VPNService) AppInfo() AppInfo {
	return AppInfo{Version: version, SupportsDiagnostics: supportsDiagnostics(), Platform: runtime.GOOS}
}

// ExportDiagnostics 让用户选择保存位置，生成脱敏后的诊断包并在访达中选中；用户取消时返回空路径。
// 用系统保存对话框而不是直接写桌面：直接写会触发 macOS 的文件夹访问授权提示。
func (s *VPNService) ExportDiagnostics() (string, error) {
	if !supportsDiagnostics() {
		return "", errors.ErrUnsupported
	}

	dialog := application.Get().Dialog.SaveFile().
		SetFilename(diagnosticsFileName(time.Now())).
		CanCreateDirectories(true)
	if home, err := os.UserHomeDir(); err == nil {
		dialog.SetDirectory(filepath.Join(home, diagnosticsDefaultDir))
	}

	path, err := dialog.PromptForSingleSelection()
	if err != nil || path == "" {
		return "", err
	}

	status, statusErr := s.Status()
	files := []diagnosticFile{{name: "status.txt", content: formatStatus(version, status, statusErr)}}
	files = append(files, collectDiagnostics()...)

	if err := saveDiagnosticsZip(path, files); err != nil {
		return "", err
	}

	if err := revealInFinder(path); err != nil {
		slog.Warn("reveal diagnostics in finder failed", "error", err)
	}

	return path, nil
}

// saveDiagnosticsZip 写入失败时删除不完整的文件，避免用户发出一个打不开的压缩包。
func saveDiagnosticsZip(path string, files []diagnosticFile) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, diagnosticsFileMode)
	if err != nil {
		return err
	}

	writeErr := writeDiagnosticsZip(file, files, time.Now())
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		os.Remove(path)
		return err
	}

	return nil
}

// callDaemon 守护进程返回的业务错误也转成 error，前端统一在 catch 里展示。
func callDaemon(req ipc.Request, timeout time.Duration) (ipc.Status, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	resp, err := ipc.Call(ctx, req)
	if err != nil {
		return ipc.Status{}, err
	}

	if resp.Error != "" {
		return resp.Status, errors.New(resp.Error)
	}

	return resp.Status, nil
}
