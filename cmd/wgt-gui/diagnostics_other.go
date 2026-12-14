//go:build (windows || guitest) && !darwin

package main

import "errors"

// Windows 的守护进程日志在只允许管理员访问的目录里，普通用户运行的界面读不到，暂不提供日志入口。
var errDiagnosticsUnsupported = errors.New("diagnostics are only supported on macOS")

func supportsDiagnostics() bool {
	return false
}

func openLogs() error {
	return errDiagnosticsUnsupported
}

func collectDiagnostics() []diagnosticFile {
	return nil
}

func revealInFinder(string) error {
	return errDiagnosticsUnsupported
}
