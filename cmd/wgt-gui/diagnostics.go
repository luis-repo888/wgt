//go:build windows || darwin || guitest

package main

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"time"

	"wgt/internal/ipc"
)

const (
	diagnosticsNamePrefix = "wgt-diagnostics-"
	diagnosticsTimeLayout = "20060102-150405"

	// redactedPath 替换 URL 中的路径：随机路径是服务端抗主动探测的口令，不能随诊断包外传。
	redactedPath = "/<secret-path>"
)

// urlWithPath 匹配带路径的 ws/wss/http/https URL，第 1 组是协议和主机，路径部分被整体替换。
// 不依赖从配置里读出的路径：守护进程不可用时 GUI 拿不到配置，日志里的拨号错误仍可能带着完整 URL。
var urlWithPath = regexp.MustCompile(`((?:wss?|https?)://[^/\s"'<>]+)/[^\s"'<>]*`)

// diagnosticFile 是诊断包里的一个文件。
type diagnosticFile struct {
	name    string
	content []byte
}

// redactSecrets 把文本里所有 URL 的路径替换为占位符，主机名保留以便排查。
func redactSecrets(text []byte) []byte {
	return urlWithPath.ReplaceAll(text, []byte("${1}"+redactedPath))
}

// diagnosticsFileName 生成带时间戳的诊断包文件名，避免多次导出互相覆盖。
func diagnosticsFileName(now time.Time) string {
	return diagnosticsNamePrefix + now.Format(diagnosticsTimeLayout) + ".zip"
}

// formatStatus 把状态查询结果写成诊断包里的 status.txt；查询失败时记录错误本身。
func formatStatus(guiVersion string, status ipc.Status, statusErr error) []byte {
	if statusErr != nil {
		return fmt.Appendf(nil, "gui version: %s\nstatus error: %v\n", guiVersion, statusErr)
	}

	statusJSON, err := json.MarshalIndent(status, "", "  ")
	if err != nil {
		return fmt.Appendf(nil, "gui version: %s\nencode status: %v\n", guiVersion, err)
	}

	return fmt.Appendf(nil, "gui version: %s\n%s\n", guiVersion, statusJSON)
}

// writeDiagnosticsZip 把文件逐个脱敏后写入 zip。
func writeDiagnosticsZip(w io.Writer, files []diagnosticFile, modified time.Time) error {
	archive := zip.NewWriter(w)

	for _, file := range files {
		header := &zip.FileHeader{
			Name:     file.name,
			Method:   zip.Deflate,
			Modified: modified,
		}

		entry, err := archive.CreateHeader(header)
		if err != nil {
			return err
		}

		if _, err := entry.Write(redactSecrets(file.content)); err != nil {
			return err
		}
	}

	return archive.Close()
}
