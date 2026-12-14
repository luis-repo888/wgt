//go:build darwin

package main

import (
	"log/slog"
	"os/exec"
	"strings"
)

// systemLanguages 返回 macOS 的首选语言列表（如 zh-Hans-CN），来自 defaults read -g AppleLanguages。
// 不用 AppleLocale：它是“地区”设置，不是界面语言。
func systemLanguages() []string {
	output, err := exec.Command("defaults", "read", "-g", "AppleLanguages").Output()
	if err != nil {
		slog.Warn("read system languages failed", "error", err)
		return nil
	}

	return parseAppleLanguages(string(output))
}

// parseAppleLanguages 解析 defaults 输出的旧式 plist 数组，例如：
//
//	(
//	    "zh-Hans-CN",
//	    "en-CN"
//	)
func parseAppleLanguages(output string) []string {
	var languages []string
	for _, line := range strings.Split(output, "\n") {
		language := strings.Trim(strings.TrimSpace(line), `(),"`)
		if language != "" {
			languages = append(languages, language)
		}
	}

	return languages
}
