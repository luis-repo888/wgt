#!/usr/bin/env bash
# 卸载 macOS 上的 wgt；配置 /etc/wgt 默认保留，加 --purge 才删除（里面有私钥）。
set -euo pipefail

main() {
    if [[ "$(id -u)" -ne 0 ]]; then
        echo "please run with sudo" >&2
        return 1
    fi

    launchctl bootout system/com.wgt.client 2>/dev/null || true

    local console_user
    console_user="$(stat -f %Su /dev/console)"
    if [[ -n "${console_user}" && "${console_user}" != "root" ]]; then
        launchctl bootout "gui/$(id -u "${console_user}")/com.wgt.gui" 2>/dev/null || true
    fi

    rm -f /Library/LaunchDaemons/com.wgt.client.plist /Library/LaunchAgents/com.wgt.gui.plist
    rm -f /usr/local/bin/wgt-client
    rm -rf "/Applications/wgt VPN.app"
    pkgutil --forget com.wgt.vpn >/dev/null 2>&1 || true

    if [[ "${1:-}" == "--purge" ]]; then
        rm -rf /etc/wgt
    fi

    echo "wgt uninstalled" >&2
}

main "$@"
