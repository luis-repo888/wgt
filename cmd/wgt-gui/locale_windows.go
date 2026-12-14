//go:build windows

package main

import (
	"log/slog"

	"golang.org/x/sys/windows"
)

// systemLanguages 返回 Windows 的显示语言列表（如 zh-CN），按用户偏好排序。
// 用 GetUserPreferredUILanguages 而不是注册表的 LocaleName：后者是“区域格式”，不是界面语言。
func systemLanguages() []string {
	languages, err := windows.GetUserPreferredUILanguages(windows.MUI_LANGUAGE_NAME)
	if err != nil {
		slog.Warn("read system languages failed", "error", err)
		return nil
	}

	return languages
}
