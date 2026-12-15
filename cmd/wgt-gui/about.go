//go:build windows || darwin || guitest

package main

import (
	"fmt"

	"wgt/internal/ipc"
)

// unknownDaemonVersion 是旧版守护进程不返回版本时的显示，与主窗口的写法一致。
const unknownDaemonVersion = "—"

// aboutCredits 生成关于面板里的说明文字：服务版本，以及与界面版本不一致时的提示。
// 界面版本由面板自己显示，这里不重复。
func aboutCredits(texts trayText, guiVersion string, status ipc.Status, statusErr error) string {
	if statusErr != nil {
		return texts.daemonUnavailable
	}

	if status.Version == "" {
		return fmt.Sprintf(texts.daemonVersionFmt, unknownDaemonVersion)
	}

	credits := fmt.Sprintf(texts.daemonVersionFmt, status.Version)
	if status.Version != guiVersion {
		credits += "\n" + texts.versionMismatch
	}

	return credits
}
