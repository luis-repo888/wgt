//go:build !windows

package netcfg

import (
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
)

// runCommand 执行系统命令，失败时把输出带进错误信息，便于排查。
func runCommand(name string, args ...string) (string, error) {
	slog.Debug("netcfg exec", "cmd", name, "args", args)

	output, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return string(output), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}

	return string(output), nil
}
