//go:build (windows || guitest) && !darwin

package main

import (
	"github.com/wailsapp/wails/v3/pkg/application"
)

// wailsLoginItem 用 Wails 自带的登录自启：Windows 写 HKCU\...\Run，Linux（仅界面测试）写 XDG autostart。
type wailsLoginItem struct {
	manager *application.AutostartManager
}

func newLoginItem(app *application.App) (loginItem, error) {
	return &wailsLoginItem{manager: app.Autostart}, nil
}

func (w *wailsLoginItem) enable() error {
	return w.manager.EnableWithOptions(application.AutostartOptions{
		Identifier: loginItemID,
		Arguments:  []string{launchedAtLoginArg},
	})
}

func (w *wailsLoginItem) disable() error {
	return w.manager.Disable()
}

func (w *wailsLoginItem) isEnabled() (bool, error) {
	return w.manager.IsEnabled()
}
