//go:build !linux

package main

import "errors"

// lockConfig 服务端只支持 Linux；其他平台只为了能编译和做静态检查。
func lockConfig(configPath string) (func(), error) {
	return nil, errors.New("wgt-server user management is only supported on linux")
}
