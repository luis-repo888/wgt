package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"

	"wgt/internal/logfile"
)

const (
	// 守护进程日志的位置与 packaging/darwin/com.wgt.client.plist 保持一致。
	daemonLogPath       = "/var/log/wgt-client.log"
	daemonStderrLogPath = "/var/log/wgt-client.stderr.log"

	consoleApp = "Console"
)

// diagnosticCommand 的输出会写进诊断包，都是只读的系统查询命令。
type diagnosticCommand struct {
	fileName string
	argv     []string
}

var diagnosticCommands = []diagnosticCommand{
	{fileName: "system/sw_vers.txt", argv: []string{"sw_vers"}},
	{fileName: "system/netstat-rn.txt", argv: []string{"netstat", "-rn"}},
	{fileName: "system/ifconfig.txt", argv: []string{"ifconfig", "-a"}},
	{fileName: "system/scutil-dns.txt", argv: []string{"scutil", "--dns"}},
}

func supportsDiagnostics() bool {
	return true
}

// logFilePaths 列出守护进程和界面的全部日志，包括轮转出的旧文件；不检查文件是否存在。
func logFilePaths() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}

	guiLogPath := filepath.Join(home, darwinLogPath)

	return []string{
		daemonLogPath,
		daemonLogPath + logfile.BackupSuffix,
		daemonStderrLogPath,
		guiLogPath,
		guiLogPath + logfile.BackupSuffix,
	}, nil
}

// openLogs 用系统自带的「控制台」打开现有的日志文件。
func openLogs() error {
	paths, err := logFilePaths()
	if err != nil {
		return err
	}

	args := []string{"-a", consoleApp}
	for _, path := range paths {
		if fileExists(path) {
			args = append(args, path)
		}
	}

	if len(args) == 2 {
		return errors.New("no log files found")
	}

	return exec.Command("open", args...).Run()
}

// collectDiagnostics 读取日志和系统网络状态。单项失败只把原因写进对应文件，不中断导出。
func collectDiagnostics() []diagnosticFile {
	var files []diagnosticFile

	paths, err := logFilePaths()
	if err != nil {
		files = append(files, diagnosticFile{name: "logs/error.txt", content: []byte(err.Error() + "\n")})
	}

	for _, path := range paths {
		content, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			content = fmt.Appendf(nil, "read %s: %v\n", path, err)
		}

		files = append(files, diagnosticFile{name: "logs/" + filepath.Base(path), content: content})
	}

	for _, command := range diagnosticCommands {
		output, err := exec.Command(command.argv[0], command.argv[1:]...).CombinedOutput()
		if err != nil {
			output = fmt.Appendf(output, "\ncommand failed: %v\n", err)
		}

		files = append(files, diagnosticFile{name: command.fileName, content: output})
	}

	return files
}

// revealInFinder 在访达里选中导出的文件，方便用户直接拖进聊天或邮件。
func revealInFinder(path string) error {
	return exec.Command("open", "-R", path).Run()
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
