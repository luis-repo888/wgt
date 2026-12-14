#!/usr/bin/env bash
# 卸载 macOS 上的 wgt；配置 /etc/wgt 默认保留，加 --purge 才删除（里面有私钥）。
# 安装包会把本脚本放到 /usr/local/share/wgt/uninstall.sh。
set -euo pipefail

readonly SHARE_DIR="/usr/local/share/wgt"
readonly RUN_DIR="/var/run/wgt"
readonly DAEMON_LOG="/var/log/wgt-client.log"
readonly DAEMON_STDERR_LOG="/var/log/wgt-client.stderr.log"
readonly GUI_LOG="Library/Logs/wgt-gui.log"
readonly GUI_LOGIN_ITEM="Library/LaunchAgents/com.wgt.gui.plist"
readonly GUI_SETTINGS="Library/Application Support/wgt"

# remove_console_user_gui 停掉当前登录用户的菜单栏界面，删除其登录自启、界面设置和日志；没有图形会话登录时跳过。
# 其他用户的登录自启只能留下，程序删掉后 launchd 登录时找不到可执行文件，不会启动。
remove_console_user_gui() {
    local console_user
    console_user="$(stat -f %Su /dev/console)"
    if [[ -z "${console_user}" || "${console_user}" == "root" ]]; then
        return 0
    fi

    launchctl bootout "gui/$(id -u "${console_user}")/com.wgt.gui" 2>/dev/null || true

    local home
    home="$(dscl . -read "/Users/${console_user}" NFSHomeDirectory | sed 's/^NFSHomeDirectory: //')"
    rm -f "${home:?}/${GUI_LOG}" "${home:?}/${GUI_LOG}.1" "${home:?}/${GUI_LOGIN_ITEM}"
    rm -rf "${home:?}/${GUI_SETTINGS:?}"
}

main() {
    if [[ "$(id -u)" -ne 0 ]]; then
        echo "please run with sudo" >&2
        return 1
    fi

    launchctl bootout system/com.wgt.client 2>/dev/null || true
    remove_console_user_gui

    rm -f /Library/LaunchDaemons/com.wgt.client.plist /Library/LaunchAgents/com.wgt.gui.plist
    rm -f /usr/local/bin/wgt-client
    rm -rf "/Applications/wgt VPN.app" "${SHARE_DIR:?}" "${RUN_DIR:?}"
    rm -f "${DAEMON_LOG}" "${DAEMON_LOG}.1" "${DAEMON_STDERR_LOG}"
    pkgutil --forget com.wgt.vpn >/dev/null 2>&1 || true

    if [[ "${1:-}" == "--purge" ]]; then
        rm -rf /etc/wgt
    fi

    echo "wgt uninstalled" >&2
}

main "$@"
