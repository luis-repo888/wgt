package main

import "golang.zx2c4.com/wireguard/tun"

// tunName 为 "utun" 时由系统分配下一个可用的 utunN。
const tunName = "utun"

// interfaceLUID 只有 Windows 需要。
func interfaceLUID(device tun.Device) uint64 {
	return 0
}
