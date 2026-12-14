//go:build windows || darwin || guitest

// wgt-gui 是 Windows/macOS 的托盘 GUI，以普通用户运行，所有操作通过 IPC 交给守护进程。
// Linux 不提供 GUI；guitest 构建标签只用于在 Linux 上做界面测试。
package main

import (
	"embed"
	"io/fs"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"wgt/internal/logfile"
)

const (
	appName     = "wgt VPN"
	appUniqueID = "com.wgt.vpn.gui"

	windowWidth  = 380
	windowHeight = 560

	// macOS 上的日志位置（相对用户主目录）和轮转阈值。
	darwinLogPath = "Library/Logs/wgt-gui.log"
	maxLogBytes   = 10 << 20
)

//go:embed frontend
var frontendFiles embed.FS

// version 由构建时的 -ldflags "-X main.version=..." 写入。
var version = "dev"

func main() {
	openLogFile()

	// 记一条启动日志：日志文件里能看到界面何时启动、是哪个版本，排查版本不一致时有依据。
	slog.Info("wgt-gui started", "version", version)

	frontend, err := fs.Sub(frontendFiles, "frontend")
	if err != nil {
		log.Fatal(err)
	}

	var window *application.WebviewWindow

	app := application.New(application.Options{
		Name:        appName,
		Description: "WireGuard over WebSocket VPN client",
		// 默认 logger 写 stderr，launchd 拉起时没人能看到；改写到 openLogFile 打开的日志。
		// 只记 Warn 及以上，避免每次打开窗口都记录静态资源请求。
		Logger: slog.New(slog.NewTextHandler(log.Writer(), &slog.HandlerOptions{Level: slog.LevelWarn})),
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

// openLogFile 在 macOS 上把日志写到 ~/Library/Logs：LaunchAgent 的 plist 不展开 ~，
// 无法用 StandardErrorPath 指到每个用户自己的目录，只能由进程自己打开。
// 打开失败不影响界面使用，日志留在 stderr。
func openLogFile() {
	if runtime.GOOS != "darwin" {
		return
	}

	home, err := os.UserHomeDir()
	if err != nil {
		log.Printf("open log file: %v", err)
		return
	}

	writer, err := logfile.Open(filepath.Join(home, darwinLogPath), maxLogBytes)
	if err != nil {
		log.Printf("open log file: %v", err)
		return
	}

	log.SetOutput(writer)
}

func showWindow(window *application.WebviewWindow) {
	if window == nil {
		return
	}

	window.Show()
	window.Focus()
}
