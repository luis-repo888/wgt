#!/bin/sh
# 安装后只刷新 systemd；首次部署请运行 /usr/share/wgt/setup-server.sh <domain>。
set -e

# 只有 systemd 正在运行时才操作服务（容器、chroot 里装包时跳过）。
if [ -d /run/systemd/system ]; then
    systemctl daemon-reload
fi
