//go:build darwin && purego

package main

import (
	"fmt"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// hasAboutPanel 为 true 时托盘菜单显示“关于”，版本信息放在关于面板里。
const hasAboutPanel = true

// showAbout 在 purego 构建（Linux 上交叉编译，不能调用 Objective-C）里用信息对话框代替标准关于面板。
// 正式发布由 build-pkg.sh 用 cgo 构建，走 about_darwin.go 里的标准面板。
func showAbout(credits string) {
	application.Get().Dialog.Info().
		SetTitle(fmt.Sprintf("%s %s", appName, version)).
		SetMessage(credits).
		Show()
}
