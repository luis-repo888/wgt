//go:build windows || darwin || guitest

package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"wgt/internal/ipc"
)

const (
	// quickCallTimeout 用于查询状态等轻量请求；connect 需要建网卡、拨号，单独给更长时间。
	quickCallTimeout   = 5 * time.Second
	connectCallTimeout = 60 * time.Second
)

// VPNService 的导出方法由 Wails 绑定给前端，前端用 "main.VPNService.<方法名>" 调用。
// 所有方法只是转发给守护进程，GUI 本身不持有任何隧道状态。
type VPNService struct{}

// Status 查询当前状态，前端定时轮询。
func (s *VPNService) Status() (ipc.Status, error) {
	return callDaemon(ipc.Request{Command: ipc.CommandStatus}, quickCallTimeout)
}

// Connect 请求守护进程建立隧道。
func (s *VPNService) Connect() (ipc.Status, error) {
	return callDaemon(ipc.Request{Command: ipc.CommandConnect}, connectCallTimeout)
}

// Disconnect 请求守护进程断开隧道。
func (s *VPNService) Disconnect() (ipc.Status, error) {
	return callDaemon(ipc.Request{Command: ipc.CommandDisconnect}, quickCallTimeout)
}

// ImportConfig 把用户选择的配置文件内容交给守护进程校验并保存。
func (s *VPNService) ImportConfig(content string) (ipc.Status, error) {
	if !json.Valid([]byte(content)) {
		return ipc.Status{}, errors.New("config file is not valid JSON")
	}

	return callDaemon(ipc.Request{
		Command: ipc.CommandImportConfig,
		Config:  json.RawMessage(content),
	}, quickCallTimeout)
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
