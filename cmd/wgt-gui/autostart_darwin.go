//go:build darwin

package main

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"
)

const (
	// launchAgentsDir 是相对用户主目录的 LaunchAgents 目录。
	launchAgentsDir     = "Library/LaunchAgents"
	launchAgentsDirMode = 0o755
	launchAgentFileMode = 0o644
)

// launchAgentLoginItem 自己写 ~/Library/LaunchAgents/com.wgt.gui.plist，而不用 Wails 的实现：
// macOS 13+ 上 Wails 走 SMAppService，不能带启动参数，无法区分登录自启和手动打开。
// 登记和取消都只改文件，下次登录生效；不调用 launchctl，避免把正在运行的界面一起停掉。
type launchAgentLoginItem struct {
	// home 是用户主目录，测试时指向临时目录。
	home string
	// executable 是写进 plist 的界面程序路径。
	executable string
}

func newLoginItem(_ *application.App) (loginItem, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}

	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}

	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return nil, err
	}

	return &launchAgentLoginItem{home: home, executable: executable}, nil
}

func (l *launchAgentLoginItem) plistPath() string {
	return filepath.Join(l.home, launchAgentsDir, loginItemID+".plist")
}

func (l *launchAgentLoginItem) enable() error {
	path := l.plistPath()
	if err := os.MkdirAll(filepath.Dir(path), launchAgentsDirMode); err != nil {
		return err
	}

	content, err := launchAgentPlist(l.executable)
	if err != nil {
		return err
	}

	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(content), launchAgentFileMode); err != nil {
		return err
	}

	if err := os.Rename(tmpPath, path); err != nil {
		os.Remove(tmpPath)
		return err
	}

	return nil
}

func (l *launchAgentLoginItem) disable() error {
	err := os.Remove(l.plistPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	return err
}

func (l *launchAgentLoginItem) isEnabled() (bool, error) {
	_, err := os.Stat(l.plistPath())
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	return true, nil
}

// launchAgentPlist 生成 plist 内容；路径做 XML 转义（app 名里有空格，可能还有 & 之类的字符）。
func launchAgentPlist(executable string) (string, error) {
	var escaped strings.Builder
	if err := xml.EscapeText(&escaped, []byte(executable)); err != nil {
		return "", err
	}

	return fmt.Sprintf(launchAgentTemplate, loginItemID, escaped.String(), launchedAtLoginArg), nil
}

// launchAgentTemplate 只在图形会话（Aqua）里启动，不设 KeepAlive：用户从菜单栏退出后不会被拉起。
const launchAgentTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>%s</string>
    <key>ProgramArguments</key>
    <array>
        <string>%s</string>
        <string>%s</string>
    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>LimitLoadToSessionType</key>
    <string>Aqua</string>
</dict>
</plist>
`
