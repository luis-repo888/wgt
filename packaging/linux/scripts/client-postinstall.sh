#!/bin/sh
# 安装后：创建可以控制 VPN 的 wgt 用户组，启用服务（不立即启动，等管理员导入配置）。
set -e

if ! getent group wgt >/dev/null; then
    groupadd --system wgt
fi

mkdir -p /etc/wgt
chmod 700 /etc/wgt

# 只有 systemd 正在运行时才操作服务（容器、chroot 里装包时跳过）。
if [ -d /run/systemd/system ]; then
    systemctl daemon-reload
    # 升级时让正在运行的服务换成新版本；没在运行时 try-restart 什么也不做。
    systemctl try-restart wgt-client.service >/dev/null 2>&1 || true
    systemctl enable wgt-client.service >/dev/null 2>&1 || true
fi
