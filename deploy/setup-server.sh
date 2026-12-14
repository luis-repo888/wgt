#!/usr/bin/env bash
# 在一台全新的 Linux 服务器上部署 wgt 服务端：内核 WireGuard + nginx（自签证书、伪装站点）+ wgt-server。
# 只生成不存在的文件，重复执行不会覆盖已有密钥和配置。
set -euo pipefail

readonly SHARE_DIR="${WGT_SHARE_DIR:-/usr/share/wgt}"
readonly WGT_DIR="/etc/wgt"
readonly WG_IFACE="wg0"
readonly WG_CONF="/etc/wireguard/${WG_IFACE}.conf"
readonly WG_PORT=51820
# 本机 18080 被占用时可以用 WGT_BACKEND_ADDR 换一个回环端口。
readonly BACKEND_ADDR="${WGT_BACKEND_ADDR:-127.0.0.1:18080}"
readonly SITE_ROOT="/var/www/wgt"
readonly NGINX_SITE="/etc/nginx/sites-available/wgt.conf"
readonly NGINX_LINK="/etc/nginx/sites-enabled/wgt.conf"
readonly SYSCTL_FILE="/etc/sysctl.d/90-wgt.conf"

usage() {
    echo "usage: $0 <domain> [tunnel-cidr, default 10.66.0.1/24] [client-allowed-ips, default tunnel subnet]" >&2
}

require_commands() {
    local cmd
    for cmd in wg wg-quick nginx openssl ip tc iptables wgt-server; do
        if ! command -v "${cmd}" >/dev/null; then
            echo "missing command: ${cmd}" >&2
            return 1
        fi
    done
}

default_iface() {
    ip -j route show default | sed -n 's/.*"dev":"\([^"]*\)".*/\1/p' | head -n1
}

# write_wg_conf 生成服务端 WG 配置；PostUp 里只允许本机访问 WG 端口，外网对 UDP 探测没有任何响应。
write_wg_conf() {
    local tunnel_cidr="$1"
    local out_iface
    out_iface="$(default_iface)"

    # umask 放在子 shell 里，避免影响后面复制的站点文件（nginx 工作进程需要能读）。
    (
        umask 077
        cat >"${WG_CONF}" <<EOF
[Interface]
Address = ${tunnel_cidr}
ListenPort = ${WG_PORT}
PrivateKey = $(wg genkey)
PostUp = iptables -I INPUT -p udp --dport ${WG_PORT} ! -i lo -j DROP
PostUp = iptables -A FORWARD -i %i -j ACCEPT
PostUp = iptables -t nat -A POSTROUTING -o ${out_iface} -j MASQUERADE
PostDown = iptables -D INPUT -p udp --dport ${WG_PORT} ! -i lo -j DROP
PostDown = iptables -D FORWARD -i %i -j ACCEPT
PostDown = iptables -t nat -D POSTROUTING -o ${out_iface} -j MASQUERADE
EOF
    )
}

render_nginx_site() {
    local domain="$1"
    local secret_path="$2"

    sed -e "s#__DOMAIN__#${domain}#g" \
        -e "s#__SECRET_PATH__#${secret_path}#g" \
        -e "s#__CERT__#${WGT_DIR}/tls/${domain}.crt#g" \
        -e "s#__KEY__#${WGT_DIR}/tls/${domain}.key#g" \
        -e "s#__BACKEND__#${BACKEND_ADDR}#g" \
        -e "s#__SITE_ROOT__#${SITE_ROOT}#g" \
        -e "s#__HTTP_PORT__#80#g" \
        -e "s#__HTTPS_PORT__#443#g" \
        "${SHARE_DIR}/nginx/wgt.conf.template" >"${NGINX_SITE}"
}

# write_server_json 生成 server.json；用户和 WG peer 之后由 wgt-server user add 管理，不写进 wg0.conf。
write_server_json() {
    local domain="$1"
    local secret_path="$2"
    local pin="$3"
    local allowed_ips="$4"
    local tunnel_cidr="$5"
    local server_pubkey
    server_pubkey="$(wg pubkey <<<"$(sed -n 's/^PrivateKey = //p' "${WG_CONF}")")"

    (
        umask 077
        cat >"${WGT_DIR}/server.json" <<EOF
{
  "listen_addr": "${BACKEND_ADDR}",
  "path": "${secret_path}",
  "wireguard_addr": "127.0.0.1:${WG_PORT}",
  "wireguard_interface": "${WG_IFACE}",
  "tunnel_cidr": "${tunnel_cidr}",
  "default_limit_mbps": 0,
  "users": [],
  "client_defaults": {
    "url": "wss://${domain}${secret_path}",
    "cert_pin_sha256": "${pin}",
    "wireguard_public_key": "${server_pubkey}",
    "allowed_ips": ["${allowed_ips}"]
  }
}
EOF
    )
}

# enable_kernel_tuning 开启转发；BBR + fq 会影响本机所有 TCP 连接，WGT_SKIP_BBR=1 时跳过。
enable_kernel_tuning() {
    echo "net.ipv4.ip_forward = 1" >"${SYSCTL_FILE}"

    if [[ "${WGT_SKIP_BBR:-0}" != "1" ]]; then
        modprobe tcp_bbr 2>/dev/null || true
        cat >>"${SYSCTL_FILE}" <<EOF
net.core.default_qdisc = fq
net.ipv4.tcp_congestion_control = bbr
EOF
    fi

    sysctl -q -p "${SYSCTL_FILE}"
}

main() {
    if [[ $# -lt 1 || $# -gt 3 ]]; then
        usage
        return 1
    fi

    local domain="$1"
    local tunnel_cidr="${2:-10.66.0.1/24}"
    local tunnel_subnet
    tunnel_subnet="$(python3 -c 'import ipaddress, sys; print(ipaddress.ip_interface(sys.argv[1]).network)' "${tunnel_cidr}")"
    local allowed_ips="${3:-${tunnel_subnet}}"

    require_commands
    mkdir -p "${WGT_DIR}/tls" "${SITE_ROOT}"
    chmod 700 "${WGT_DIR}"

    if [[ ! -e "${WG_CONF}" ]]; then
        write_wg_conf "${tunnel_cidr}"
    fi

    local pin
    if [[ ! -e "${WGT_DIR}/tls/${domain}.crt" ]]; then
        pin="$("${SHARE_DIR}/nginx/gen-selfsigned-cert.sh" "${domain}" "${WGT_DIR}/tls")"
    else
        pin="$(openssl x509 -in "${WGT_DIR}/tls/${domain}.crt" -pubkey -noout |
            openssl pkey -pubin -outform der | openssl dgst -sha256 -hex | awk '{print $NF}')"
    fi

    if [[ ! -e "${WGT_DIR}/server.json" ]]; then
        local secret_path
        secret_path="/$(openssl rand -hex 12)"
        write_server_json "${domain}" "${secret_path}" "${pin}" "${allowed_ips}" "${tunnel_cidr}"
    fi

    local configured_path
    configured_path="$(sed -n 's/.*"path": "\([^"]*\)".*/\1/p' "${WGT_DIR}/server.json")"
    cp -rn "${SHARE_DIR}/nginx/site/." "${SITE_ROOT}/"
    render_nginx_site "${domain}" "${configured_path}"
    ln -sf "${NGINX_SITE}" "${NGINX_LINK}"
    nginx -t

    enable_kernel_tuning
    systemctl enable --now "wg-quick@${WG_IFACE}"
    systemctl enable --now wgt-server
    # nginx 可能未启动或被禁用：先确保开机自启并运行，再加载新站点。
    systemctl enable --now nginx
    systemctl reload nginx

    echo "done. add users with: wgt-server user add <user-id>" >&2
    echo "upgrading from 0.1.x (peers in ${WG_CONF})? run once: wgt-server user migrate" >&2
}

main "$@"
