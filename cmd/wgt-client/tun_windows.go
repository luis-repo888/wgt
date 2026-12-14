package main

import "golang.zx2c4.com/wireguard/tun"

// tunName 是 wintun 网卡在“网络连接”里显示的名字。
const tunName = "wgt"

// interfaceLUID 返回 wintun 网卡的 LUID，winipcfg 用它定位网卡。
func interfaceLUID(device tun.Device) uint64 {
	nativeTun, ok := device.(*tun.NativeTun)
	if !ok {
		return 0
	}

	return nativeTun.LUID()
}
