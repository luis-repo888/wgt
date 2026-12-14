//go:build windows || darwin || guitest

// wgt-gui 是 Windows/macOS 的托盘 GUI，以普通用户运行，所有操作通过 IPC 交给守护进程。
// Linux 不提供 GUI；guitest 构建标签只用于在 Linux 上做界面测试。
package main

import (
	"embed"
	"io/fs"
	"log"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

const (
	appName     = "wgt VPN"
	appUniqueID = "com.wgt.vpn.gui"

	windowWidth  = 380
	windowHeight = 560
)

//go:embed frontend
var frontendFiles embed.FS

func main() {
	frontend, err := fs.Sub(frontendFiles, "frontend")
	if err != nil {
		log.Fatal(err)
	}

	var window *application.WebviewWindow

	app := application.New(application.Options{
		Name:        appName,
		Description: "WireGuard over WebSocket VPN client",
		Services: []application.Service{
			application.NewService(&VPNService{}),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(frontend),
		},
		Mac: application.MacOptions{
			// 只在菜单栏显示图标，不占用 Dock。
			ActivationPolicy: application.ActivationPolicyAccessory,
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: appUniqueID,
			OnSecondInstanceLaunch: func(application.SecondInstanceData) {
				showWindow(window)
			},
		},
	})

	window = app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            appName,
		Width:            windowWidth,
		Height:           windowHeight,
		DisableResize:    true,
		URL:              "/",
		BackgroundColour: application.NewRGB(0x1b, 0x1d, 0x21),
	})

	// 关闭窗口只是隐藏到托盘，隧道由守护进程维持，退出走托盘菜单。
	window.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		window.Hide()
		event.Cancel()
	})

	newTray(app, window).start()

	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}

func showWindow(window *application.WebviewWindow) {
	if window == nil {
		return
	}

	window.Show()
	window.Focus()
}
