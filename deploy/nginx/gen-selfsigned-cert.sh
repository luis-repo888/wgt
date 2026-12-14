#!/usr/bin/env bash
# 生成 nginx 使用的自签证书（ECDSA P-256），并打印客户端配置需要的 SPKI SHA-256 指纹。
set -euo pipefail

readonly CERT_DAYS=825
readonly KEY_MODE=600

usage() {
    echo "usage: $0 <domain> <output-dir>" >&2
}

# print_pin 输出证书公钥（SPKI）的 SHA-256，与客户端 cert_pin_sha256 的算法一致。
print_pin() {
    local cert_file="$1"

    openssl x509 -in "${cert_file}" -pubkey -noout |
        openssl pkey -pubin -outform der |
        openssl dgst -sha256 -hex |
        awk '{print $NF}'
}

main() {
    if [[ $# -ne 2 ]]; then
        usage
        return 1
    fi

    local domain="$1"
    local out_dir="$2"
    local key_file="${out_dir}/${domain}.key"
    local cert_file="${out_dir}/${domain}.crt"

    mkdir -p "${out_dir}"

    if [[ -e "${key_file}" || -e "${cert_file}" ]]; then
        echo "refusing to overwrite existing ${key_file} or ${cert_file}" >&2
        return 1
    fi

    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 \
        -nodes -days "${CERT_DAYS}" \
        -subj "/CN=${domain}" \
        -addext "subjectAltName=DNS:${domain}" \
        -keyout "${key_file}" -out "${cert_file}" 2>/dev/null
    chmod "${KEY_MODE}" "${key_file}"

    echo "key:  ${key_file}" >&2
    echo "cert: ${cert_file}" >&2
    print_pin "${cert_file}"
}

main "$@"
