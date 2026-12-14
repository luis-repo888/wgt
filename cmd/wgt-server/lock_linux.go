//go:build linux

package main

import (
	"fmt"
	"os"
	"syscall"
)

const lockFileMode = 0o600

// lockConfig 对 server.json 加排他锁，避免两个 user 命令同时修改；返回解锁函数。
// 锁加在单独的 .lock 文件上：server.json 本身会被原子替换，锁住它没有意义。
func lockConfig(configPath string) (func(), error) {
	file, err := os.OpenFile(configPath+".lock", os.O_RDWR|os.O_CREATE, lockFileMode)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}

	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		file.Close()
		return nil, fmt.Errorf("lock server config: %w", err)
	}

	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		file.Close()
	}, nil
}
