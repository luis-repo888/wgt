#!/bin/sh
# 卸载前停止服务，守护进程退出时会还原路由和 DNS；配置文件保留在 /etc/wgt。
set -e

# 只有 systemd 正在运行时才操作服务（容器、chroot 里装包时跳过）。
if [ -d /run/systemd/system ]; then
    systemctl disable --now wgt-client.service >/dev/null 2>&1 || true
fi
