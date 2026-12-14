package main

import "golang.zx2c4.com/wireguard/tun"

const tunName = "wgt0"

// interfaceLUID 只有 Windows 需要。
func interfaceLUID(device tun.Device) uint64 {
	return 0
}
