#!/bin/sh
# 卸载前停止桥接服务；WireGuard、nginx 配置和 /etc/wgt 保留，避免误删用户数据。
set -e

# 升级时也会调用本脚本（deb 参数为 upgrade，rpm 为 1），这时不能 disable，否则升级后开机不再自启。
case "$1" in
    remove | 0) ;;
    *) exit 0 ;;
esac

# 只有 systemd 正在运行时才操作服务（容器、chroot 里装包时跳过）。
if [ -d /run/systemd/system ]; then
    systemctl disable --now wgt-server.service >/dev/null 2>&1 || true
fi
