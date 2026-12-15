//go:build windows || darwin || guitest

package main

import "wgt/internal/ipc"

// trayText 是托盘菜单和提示里用到的文字；主窗口的文字在 frontend/i18n.js 里。
type trayText struct {
	openWindow string
	connect    string
	disconnect string
	openLogs   string
	versionFmt string
	quit       string

	// 关于面板（只在 macOS 上有）的菜单项和说明文字。
	about             string
	daemonVersionFmt  string
	daemonUnavailable string
	versionMismatch   string

	stateConnected    string
	stateConnecting   string
	stateError        string
	stateDisconnected string
}

// trayTexts 按界面语言索引。
var trayTexts = map[Language]trayText{
	LanguageChinese: {
		openWindow: "打开主窗口",
		connect:    "连接",
		disconnect: "断开",
		openLogs:   "打开日志",
		versionFmt: "版本 %s",
		quit:       "退出界面",

		about:             "关于 wgt VPN",
		daemonVersionFmt:  "后台服务版本 %s",
		daemonUnavailable: "后台服务未运行，无法读取版本",
		versionMismatch:   "界面与后台服务版本不一致，请重新安装。",

		stateConnected:    "已连接",
		stateConnecting:   "正在连接",
		stateError:        "连接异常",
		stateDisconnected: "未连接",
	},
	LanguageEnglish: {
		openWindow: "Open Window",
		connect:    "Connect",
		disconnect: "Disconnect",
		openLogs:   "Open Logs",
		versionFmt: "Version %s",
		quit:       "Quit",

		about:             "About wgt VPN",
		daemonVersionFmt:  "Service version %s",
		daemonUnavailable: "Service is not running, version unknown",
		versionMismatch:   "App and service versions differ, please reinstall.",

		stateConnected:    "Connected",
		stateConnecting:   "Connecting",
		stateError:        "Connection error",
		stateDisconnected: "Disconnected",
	},
}

// textsFor 返回指定语言的托盘文字，未知语言用中文。
func textsFor(language Language) trayText {
	texts, ok := trayTexts[language]
	if !ok {
		return trayTexts[LanguageChinese]
	}

	return texts
}

// stateLabel 是托盘提示里的状态文字。
func (t trayText) stateLabel(state ipc.State) string {
	switch state {
	case ipc.StateConnected:
		return t.stateConnected
	case ipc.StateConnecting:
		return t.stateConnecting
	case ipc.StateError:
		return t.stateError
	default:
		return t.stateDisconnected
	}
}
