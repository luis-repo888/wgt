//go:build guitest && !windows && !darwin

package main

import (
	"os"
	"strings"
)

// localeEnvVars 按 gettext 的优先级排列。
var localeEnvVars = []string{"LANGUAGE", "LC_ALL", "LC_MESSAGES", "LANG"}

// systemLanguages 在 Linux 界面测试构建里读 LANGUAGE / LC_ALL / LC_MESSAGES / LANG 环境变量。
func systemLanguages() []string {
	for _, name := range localeEnvVars {
		languages := parseLocaleEnv(os.Getenv(name))
		if len(languages) > 0 {
			return languages
		}
	}

	return nil
}

// parseLocaleEnv 解析 "zh_CN.UTF-8" 或 LANGUAGE 的 "zh_CN:en" 形式；C / POSIX 不代表任何语言。
func parseLocaleEnv(value string) []string {
	var languages []string
	for _, item := range strings.Split(value, ":") {
		language, _, _ := strings.Cut(item, ".")
		if language == "" || language == "C" || language == "POSIX" {
			continue
		}
		languages = append(languages, language)
	}

	return languages
}
