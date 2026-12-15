#!/usr/bin/env bash
# 在 macOS 上构建 wgt 安装包（.pkg）。需要 Go 和 Xcode 命令行工具。
# 设置 SIGN_APP_IDENTITY / SIGN_PKG_IDENTITY 时进行代码签名；再设置 NOTARY_PROFILE 时提交公证。
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
readonly REPO_ROOT
readonly PKG_ID="com.wgt.vpn"
readonly APP_NAME="wgt VPN.app"
# MACOS_MIN_VERSION 不能低于 Go 工具链支持的最低版本（Go 1.27 为 13.0）；
# 同时用于 cgo 编译参数和 Info.plist，避免两处不一致。
readonly MACOS_MIN_VERSION="13.0"
readonly UNINSTALL_DIR="usr/local/share/wgt"

# 全局变量：EXIT trap 在 main 返回后才执行，局部变量那时已不可见。
work_dir=""

build_binaries() {
    local out_dir="$1"
    local version="$2"
    local ldflags="-s -w -X main.version=${version}"
    local min_version_flag="-mmacosx-version-min=${MACOS_MIN_VERSION}"

    # 在 Mac 上用默认的 cgo 后端构建 GUI，这是 Wails 官方支持的方式。
    # 不指定最低版本时 clang 按本机系统版本编译，GUI 在旧系统上可能无法运行。
    GOOS=darwin GOARCH=amd64 CGO_ENABLED=1 \
        CGO_CFLAGS="-O2 -g ${min_version_flag}" CGO_LDFLAGS="-O2 -g ${min_version_flag}" \
        go build -trimpath -ldflags "${ldflags}" \
        -o "${out_dir}/wgt-gui" "${REPO_ROOT}/cmd/wgt-gui"
    GOOS=darwin GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "${ldflags}" \
        -o "${out_dir}/wgt-client" "${REPO_ROOT}/cmd/wgt-client"
}

assemble_root() {
    local root="$1"
    local bin_dir="$2"
    local version="$3"
    local app="${root}/Applications/${APP_NAME}"
    # Info.plist 的两个版本字段只能是数字和点，开发版去掉 -dev.N 后缀；完整版本号写在二进制里。
    local bundle_version="${version%%-*}"

    mkdir -p "${app}/Contents/MacOS" "${app}/Contents/Resources" "${root}/usr/local/bin" \
        "${root}/${UNINSTALL_DIR}" "${root}/Library/LaunchDaemons"

    cp "${bin_dir}/wgt-gui" "${app}/Contents/MacOS/wgt-gui"
    cp "${REPO_ROOT}/packaging/darwin/wgt.icns" "${app}/Contents/Resources/wgt.icns"
    sed -e "s/__VERSION__/${bundle_version}/g" -e "s/__MIN_MACOS__/${MACOS_MIN_VERSION}/g" \
        "${REPO_ROOT}/packaging/darwin/Info.plist" >"${app}/Contents/Info.plist"
    install -m 755 "${bin_dir}/wgt-client" "${root}/usr/local/bin/wgt-client"
    install -m 755 "${REPO_ROOT}/packaging/darwin/uninstall.sh" "${root}/${UNINSTALL_DIR}/uninstall.sh"
    install -m 644 "${REPO_ROOT}/packaging/darwin/com.wgt.client.plist" "${root}/Library/LaunchDaemons/"
}

sign_binaries() {
    local root="$1"

    if [[ -z "${SIGN_APP_IDENTITY:-}" ]]; then
        echo "SIGN_APP_IDENTITY not set, skipping code signing (Gatekeeper will warn users)" >&2
        return 0
    fi

    codesign --force --options runtime --timestamp --sign "${SIGN_APP_IDENTITY}" "${root}/usr/local/bin/wgt-client"
    codesign --force --options runtime --timestamp --sign "${SIGN_APP_IDENTITY}" "${root}/Applications/${APP_NAME}"
}

build_pkg() {
    local root="$1"
    local version="$2"
    local output="$3"
    local unsigned="${work_dir}/unsigned.pkg"

    pkgbuild --root "${root}" --identifier "${PKG_ID}" --version "${version}" \
        --scripts "${REPO_ROOT}/packaging/darwin/scripts" --install-location / "${unsigned}"

    if [[ -z "${SIGN_PKG_IDENTITY:-}" ]]; then
        cp "${unsigned}" "${output}"
        return 0
    fi

    productsign --sign "${SIGN_PKG_IDENTITY}" "${unsigned}" "${output}"

    if [[ -n "${NOTARY_PROFILE:-}" ]]; then
        xcrun notarytool submit "${output}" --keychain-profile "${NOTARY_PROFILE}" --wait
        xcrun stapler staple "${output}"
    fi
}

main() {
    if [[ "$(uname -s)" != "Darwin" ]]; then
        echo "this script must run on macOS" >&2
        return 1
    fi

    local version="${1:-}"
    if [[ -z "${version}" ]]; then
        version="$("${REPO_ROOT}/packaging/version.sh")"
    fi

    local output="${REPO_ROOT}/dist/wgt-client-${version}-macos-intel.pkg"

    work_dir="$(mktemp -d)"
    trap 'rm -rf "${work_dir:?}"' EXIT

    build_binaries "${work_dir}/bin" "${version}"
    assemble_root "${work_dir}/root" "${work_dir}/bin" "${version}"
    sign_binaries "${work_dir}/root"

    mkdir -p "${REPO_ROOT}/dist"
    build_pkg "${work_dir}/root" "${version}" "${output}"
    echo "built ${output}" >&2
}

main "$@"
