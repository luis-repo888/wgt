//go:build darwin

package main

import (
	"bytes"
	"testing"

	"wgt/internal/ipc"
)

// 每个连接状态都要有嵌入的模板图标，否则菜单栏会停在上一个状态的图标上。
func TestTrayIconsEmbeddedForEveryState(t *testing.T) {
	pngSignature := []byte("\x89PNG")
	for _, state := range []ipc.State{ipc.StateConnected, ipc.StateConnecting, ipc.StateDisconnected, ipc.StateError} {
		data, err := trayIconFiles.ReadFile("trayicons/" + string(state) + ".png")
		if err != nil {
			t.Errorf("state %s: %v", state, err)
			continue
		}
		if !bytes.HasPrefix(data, pngSignature) {
			t.Errorf("state %s: not a PNG file", state)
		}
	}
}
