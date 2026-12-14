//go:build windows

package main

import (
	"context"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows/svc"
)

// configPath 所在目录的 ACL 由安装程序设置为只允许 SYSTEM 和 Administrators 访问。
const configPath = `C:\ProgramData\wgt\client.json`

// serviceName 与安装程序注册的服务名一致。
const serviceName = "wgt-client"

const logFileName = "wgt-client.log"

// runService 由服务控制管理器启动时以服务方式运行；在命令行直接运行时退化为前台进程，便于调试。
func runService(options serviceOptions) error {
	isService, err := svc.IsWindowsService()
	if err != nil {
		return err
	}

	if !isService {
		return serveDaemon(context.Background(), options)
	}

	logFile, err := openLogFile()
	if err == nil {
		defer logFile.Close()
	}

	return svc.Run(serviceName, &windowsService{options: options})
}

// openLogFile 服务没有控制台，日志写到配置目录下的文件。
func openLogFile() (*os.File, error) {
	path := filepath.Join(filepath.Dir(configPath), logFileName)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}

	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}

	var writer io.Writer = file
	slog.SetDefault(slog.New(slog.NewTextHandler(writer, nil)))
	log.SetOutput(writer)

	return file, nil
}

type windowsService struct {
	options serviceOptions
}

// Execute 实现 svc.Handler：收到 Stop/Shutdown 时取消 ctx，等待隧道清理完成后退出。
func (s *windowsService) Execute(args []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown

	status <- svc.Status{State: svc.StartPending}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serveDaemon(ctx, s.options)
	}()

	status <- svc.Status{State: svc.Running, Accepts: accepted}

	for {
		select {
		case err := <-done:
			cancel()
			if err != nil {
				slog.Error("service exited", "error", err)
				return false, 1
			}
			return false, 0
		case req := <-requests:
			switch req.Cmd {
			case svc.Interrogate:
				status <- req.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				if err := <-done; err != nil {
					slog.Error("service stopped with error", "error", err)
				}
				return false, 0
			}
		}
	}
}
