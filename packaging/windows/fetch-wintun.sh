#!/usr/bin/env bash
# 下载官方 wintun 发行包，校验 SHA-256 后取出 amd64 的 wintun.dll。
set -euo pipefail

readonly DOWNLOAD_BASE="https://www.wintun.net/builds"

# 全局变量：EXIT trap 在 main 返回后才执行，局部变量那时已不可见。
tmp_dir=""

main() {
    if [[ $# -ne 3 ]]; then
        echo "usage: $0 <version> <sha256> <output-dll>" >&2
        return 1
    fi

    local version="$1"
    local expected_sha="$2"
    local output="$3"

    tmp_dir="$(mktemp -d)"
    trap 'rm -rf "${tmp_dir:?}"' EXIT

    local archive="${tmp_dir}/wintun.zip"
    curl -fsSL -o "${archive}" "${DOWNLOAD_BASE}/wintun-${version}.zip"

    local actual_sha
    actual_sha="$(sha256sum "${archive}" | awk '{print $1}')"
    if [[ "${actual_sha}" != "${expected_sha}" ]]; then
        echo "wintun checksum mismatch: got ${actual_sha}, want ${expected_sha}" >&2
        return 1
    fi

    python3 -c 'import sys, zipfile; open(sys.argv[3], "wb").write(zipfile.ZipFile(sys.argv[1]).read(sys.argv[2]))' \
        "${archive}" "wintun/bin/amd64/wintun.dll" "${output}"
    echo "wrote ${output}" >&2
}

main "$@"
