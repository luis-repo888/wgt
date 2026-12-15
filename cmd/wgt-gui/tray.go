//go:build windows || darwin || guitest

package main

import (
	"fmt"
	"log/slog"
	"runtime"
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

	openItem *application.MenuItem
	// toggleItem 合并了连接和断开：已连接或正在连接时是“断开”，否则是“连接”。
	toggleItem *application.MenuItem
	logsItem   *application.MenuItem
	// infoItem 在 macOS 上是“关于”，其他平台是灰色的版本号。
	infoItem *application.MenuItem
	quitItem *application.MenuItem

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
	t.toggleItem.SetLabel(t.toggleLabel(t.lastState))
	if t.logsItem != nil {
		t.logsItem.SetLabel(t.texts.openLogs)
	}
	if hasAboutPanel {
		t.infoItem.SetLabel(t.texts.about)
	} else {
		t.infoItem.SetLabel(fmt.Sprintf(t.texts.versionFmt, version))
	}
	t.quitItem.SetLabel(t.texts.quit)
}

// toggleLabel 是合并后的连接/断开菜单项在某个状态下的文字。
func (t *tray) toggleLabel(state ipc.State) string {
	if isActiveState(state) {
		return t.texts.disconnect
	}

	return t.texts.connect
}

func isActiveState(state ipc.State) bool {
	return state == ipc.StateConnected || state == ipc.StateConnecting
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

	t.toggleItem = menu.Add("").OnClick(func(*application.Context) {
		go t.toggle()
	})
	menu.AddSeparator()

	if supportsDiagnostics() {
		t.logsItem = menu.Add("").OnClick(func(*application.Context) {
			if err := openLogs(); err != nil {
				slog.Warn("open logs failed", "error", err)
			}
		})
	}
	if hasAboutPanel {
		t.infoItem = menu.Add("").OnClick(func(*application.Context) {
			go t.showAbout()
		})
	} else {
		t.infoItem = menu.Add("").SetEnabled(false)
	}
	menu.AddSeparator()

	t.quitItem = menu.Add("").OnClick(func(*application.Context) {
		t.app.Quit()
	})
	t.applyTexts()

	t.icon.SetMenu(menu)

	// macOS 上左键、右键都只弹出菜单（不注册点击处理时 Wails 的默认行为），主窗口从菜单进入；
	// Windows 托盘习惯左键打开主窗口，保持不变。
	if runtime.GOOS != "darwin" {
		t.icon.OnClick(func() {
			showWindow(t.window)
		})
	}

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

// toggle 按点击时的状态决定断开还是连接；托盘不选服务器，连接上次用的那台。
func (t *tray) toggle() {
	t.mu.Lock()
	isActive := isActiveState(t.lastState)
	t.mu.Unlock()

	if isActive {
		t.runAction((&VPNService{}).Disconnect)
		return
	}

	t.runAction(func() (ipc.Status, error) { return (&VPNService{}).Connect("") })
}

// showAbout 打开关于面板，说明文字里带上守护进程的版本，所以每次打开时现查状态。
func (t *tray) showAbout() {
	status, err := (&VPNService{}).Status()

	t.mu.Lock()
	texts := t.texts
	t.mu.Unlock()

	showAbout(aboutCredits(texts, version, status, err))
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

	// 导入了多台服务器但从没连过时没有默认服务器，需要在主窗口里选，这时“连接”不可用。
	t.toggleItem.SetEnabled(isActiveState(state) || status.Server != "")

	if state == t.lastState {
		return
	}
	t.lastState = state

	t.toggleItem.SetLabel(t.toggleLabel(state))
	setTrayIcon(t.icon, state)
	t.icon.SetTooltip(appName + " · " + t.texts.stateLabel(state))
}
