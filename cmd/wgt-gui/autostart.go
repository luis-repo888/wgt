//go:build windows || darwin || guitest

package main

import "slices"

const (
	// launchedAtLoginArg 由登录自启的登记带上，用来区分“登录时自动启动”和“用户手动打开”。
	launchedAtLoginArg = "-autostart"

	// loginItemID 是登录自启的登记名：macOS 的 launchd Label / plist 文件名，Windows 的 Run 值名。
	loginItemID = "com.wgt.gui"
)

// loginItem 是当前用户的登录自启登记。
type loginItem interface {
	enable() error
	disable() error
	isEnabled() (bool, error)
}

// launchedAtLogin 判断本进程是否由登录自启拉起。
func launchedAtLogin(args []string) bool {
	return slices.Contains(args, launchedAtLoginArg)
}
