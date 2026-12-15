//go:build darwin

package main

import (
	"embed"
	"log/slog"

	"github.com/wailsapp/wails/v3/pkg/application"

	"wgt/internal/ipc"
)

// trayIconFiles 是菜单栏的单色模板图标，由 packaging/icons/generate.sh 从同目录的 SVG 生成。
//
//go:embed trayicons/*.png
var trayIconFiles embed.FS

// setTrayIcon 设置菜单栏图标：macOS 菜单栏习惯用单色模板图标，由系统按深浅色模式着色，
// 连接状态用盾牌的形状区分（实心、空心、三个点、感叹号），不依赖颜色。
func setTrayIcon(icon *application.SystemTray, state ipc.State) {
	name := string(ipc.StateDisconnected)
	switch state {
	case ipc.StateConnected, ipc.StateConnecting, ipc.StateError:
		name = string(state)
	}

	data, err := trayIconFiles.ReadFile("trayicons/" + name + ".png")
	if err != nil {
		slog.Warn("load tray icon failed", "state", state, "error", err)
		return
	}

	icon.SetTemplateIcon(data)
}
