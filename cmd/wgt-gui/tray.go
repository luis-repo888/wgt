//go:build windows || darwin || guitest

package main

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"wgt/internal/ipc"
)

// trayRefreshInterval 决定托盘图标反映状态变化的延迟；窗口打开时前端另有更快的轮询。
const trayRefreshInterval = 3 * time.Second

// tray 管理托盘图标、提示文字和菜单，状态来自定时查询守护进程。
type tray struct {
	app    *application.App
	window *application.WebviewWindow
	icon   *application.SystemTray

	openItem       *application.MenuItem
	connectItem    *application.MenuItem
	disconnectItem *application.MenuItem
	logsItem       *application.MenuItem
	versionItem    *application.MenuItem
	quitItem       *application.MenuItem

	// texts 是当前界面语言的文字，切换语言时整体替换。
	texts trayText

	// mu 保护 lastState：定时刷新和菜单操作在不同 goroutine 里调用 apply。
	mu sync.Mutex

	// lastState 用于只在状态变化时更新图标，避免托盘闪烁。
	lastState ipc.State
}

func newTray(app *application.App, window *application.WebviewWindow, language Language) *tray {
	return &tray{app: app, window: window, texts: textsFor(language)}
}

// setLanguage 切换托盘菜单和提示的语言。
func (t *tray) setLanguage(language Language) {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.texts = textsFor(language)
	t.applyTexts()
	t.icon.SetTooltip(appName + " · " + t.texts.stateLabel(t.lastState))
}

// applyTexts 把当前语言的文字写到菜单项上；调用方负责并发保护（start 时还没有其他 goroutine）。
func (t *tray) applyTexts() {
	t.openItem.SetLabel(t.texts.openWindow)
	t.connectItem.SetLabel(t.texts.connect)
	t.disconnectItem.SetLabel(t.texts.disconnect)
	if t.logsItem != nil {
		t.logsItem.SetLabel(t.texts.openLogs)
	}
	t.versionItem.SetLabel(fmt.Sprintf(t.texts.versionFmt, version))
	t.quitItem.SetLabel(t.texts.quit)
}

// start 创建托盘并开始后台刷新。
func (t *tray) start() {
	t.icon = t.app.SystemTray.New()
	t.icon.SetTooltip(appName)

	menu := t.app.NewMenu()
	t.openItem = menu.Add("").OnClick(func(*application.Context) {
		showWindow(t.window)
	})
	menu.AddSeparator()

	t.connectItem = menu.Add("").OnClick(func(*application.Context) {
		// 托盘不选服务器，连接上次用的那台。
		go t.runAction(func() (ipc.Status, error) { return (&VPNService{}).Connect("") })
	})
	t.disconnectItem = menu.Add("").OnClick(func(*application.Context) {
		go t.runAction((&VPNService{}).Disconnect)
	})
	menu.AddSeparator()

	if supportsDiagnostics() {
		t.logsItem = menu.Add("").OnClick(func(*application.Context) {
			if err := openLogs(); err != nil {
				slog.Warn("open logs failed", "error", err)
			}
		})
	}
	t.versionItem = menu.Add("").SetEnabled(false)
	menu.AddSeparator()

	t.quitItem = menu.Add("").OnClick(func(*application.Context) {
		t.app.Quit()
	})
	t.applyTexts()

	t.icon.SetMenu(menu)
	t.icon.OnClick(func() {
		showWindow(t.window)
	})

	t.apply(ipc.Status{State: ipc.StateDisconnected}, nil)
	go t.refreshLoop()
}

func (t *tray) refreshLoop() {
	ticker := time.NewTicker(trayRefreshInterval)
	defer ticker.Stop()

	for range ticker.C {
		status, err := (&VPNService{}).Status()
		t.apply(status, err)
	}
}

// runAction 执行托盘菜单触发的操作，结果立即反映到托盘上。
func (t *tray) runAction(action func() (ipc.Status, error)) {
	status, err := action()
	if err != nil {
		slog.Warn("tray action failed", "error", err)
	}

	t.apply(status, err)
}

// apply 根据状态更新图标、提示文字和菜单可用性。
func (t *tray) apply(status ipc.Status, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	state := status.State
	if err != nil && state == "" {
		state = ipc.StateError
	}

	// 导入了多台服务器但从没连过时没有默认服务器，需要在主窗口里选。
	t.connectItem.SetEnabled(status.Server != "" && (state == ipc.StateDisconnected || state == ipc.StateError))
	t.disconnectItem.SetEnabled(state == ipc.StateConnected || state == ipc.StateConnecting)

	if state == t.lastState {
		return
	}
	t.lastState = state

	t.icon.SetIcon(statusIcon(state))
	t.icon.SetTooltip(appName + " · " + t.texts.stateLabel(state))
}
