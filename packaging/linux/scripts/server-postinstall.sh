#!/bin/sh
# 安装后只刷新 systemd；首次部署请运行 /usr/share/wgt/setup-server.sh <domain>。
set -e

# 只有 systemd 正在运行时才操作服务（容器、chroot 里装包时跳过）。
if [ -d /run/systemd/system ]; then
    systemctl daemon-reload
    # 升级时让正在运行的服务换成新版本；没在运行时 try-restart 什么也不做。
    systemctl try-restart wgt-server.service >/dev/null 2>&1 || true
fi
