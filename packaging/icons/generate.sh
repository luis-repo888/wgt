#!/usr/bin/env bash
# 从 SVG 源文件重新生成所有图标：macOS 的 .icns、Windows 的 .ico、macOS 菜单栏的模板图标 PNG。
# 只能在 macOS 上运行：用已安装的 Google Chrome 无头模式把 SVG 渲染成 PNG，再用 Wails CLI 打包成图标文件。
# 生成结果提交进仓库，平时构建（包括在 Linux 上交叉编译）不需要运行本脚本。
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
readonly REPO_ROOT
readonly ICON_DIR="${REPO_ROOT}/packaging/icons"
readonly SOURCE_SVG="${ICON_DIR}/wgt.svg"
readonly MAC_ICON="${REPO_ROOT}/packaging/darwin/wgt.icns"
readonly WINDOWS_ICON="${REPO_ROOT}/packaging/windows/wgt.ico"
readonly TRAY_ICON_DIR="${REPO_ROOT}/cmd/wgt-gui/trayicons"
readonly TRAY_STATES=(connected connecting disconnected error)

readonly CHROME="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
# 与 go.mod 里的 Wails 版本保持一致。
readonly WAILS_CLI="github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0"

readonly APP_ICON_SIZE=1024
# 菜单栏图标按 22pt 设计，导出 2 倍图适配 Retina；Wails 会把它缩放到菜单栏高度。
readonly TRAY_ICON_SIZE=44
readonly SOURCE_VIEWBOX="0 0 1024 1024"
# Windows 图标习惯铺满画布，只取 macOS 网格里的圆角方形主体。
readonly WINDOWS_VIEWBOX="100 100 824 824"
readonly ICO_SIZES="256,128,64,48,32,24,16"

# 全局变量：EXIT trap 在 main 返回后才执行，局部变量那时已不可见。
work_dir=""

# render_png 把 SVG 渲染成透明背景、边长为 size 像素的方形 PNG。
render_png() {
    local svg="$1"
    local size="$2"
    local output="$3"
    local name
    name="$(basename "${output}" .png)"

    cat >"${work_dir}/${name}.html" <<EOF
<!DOCTYPE html>
<html><head><style>
html, body { margin: 0; background: transparent; }
img { display: block; width: ${size}px; height: ${size}px; }
</style></head><body><img src="file://${svg}"></body></html>
EOF

    "${CHROME}" --headless=new --disable-gpu --hide-scrollbars --no-first-run \
        --user-data-dir="${work_dir}/chrome-${name}" --default-background-color=00000000 \
        --force-device-scale-factor=1 --window-size="${size},${size}" \
        --screenshot="${output}" "file://${work_dir}/${name}.html" >/dev/null 2>&1

    if [[ ! -s "${output}" ]]; then
        echo "failed to render ${output}" >&2
        return 1
    fi
}

# install_wails_cli 把 Wails CLI 装到临时目录；显式指定本机平台，避免 go env 里设置的 GOOS 让它编成别的系统的程序。
install_wails_cli() {
    GOOS="$(go env GOHOSTOS)" GOARCH="$(go env GOHOSTARCH)" GOBIN="${work_dir}/bin" go install "${WAILS_CLI}"
}

main() {
    if [[ "$(uname -s)" != "Darwin" ]]; then
        echo "this script must run on macOS" >&2
        return 1
    fi

    if [[ ! -x "${CHROME}" ]]; then
        echo "Google Chrome not found at ${CHROME}" >&2
        return 1
    fi

    work_dir="$(mktemp -d)"
    trap 'rm -rf "${work_dir:?}"' EXIT

    sed "s/viewBox=\"${SOURCE_VIEWBOX}\"/viewBox=\"${WINDOWS_VIEWBOX}\"/" "${SOURCE_SVG}" >"${work_dir}/windows.svg"
    render_png "${SOURCE_SVG}" "${APP_ICON_SIZE}" "${work_dir}/mac.png"
    render_png "${work_dir}/windows.svg" "${APP_ICON_SIZE}" "${work_dir}/windows.png"
    install_wails_cli

    # Wails 每次同时输出 .icns 和 .ico，两个平台的原图不同，各跑一次、只保留需要的那个。
    "${work_dir}/bin/wails3" generate icons -input "${work_dir}/mac.png" \
        -macfilename "${MAC_ICON}" -windowsfilename "${work_dir}/unused.ico"
    "${work_dir}/bin/wails3" generate icons -input "${work_dir}/windows.png" -sizes "${ICO_SIZES}" \
        -macfilename "${work_dir}/unused.icns" -windowsfilename "${WINDOWS_ICON}"

    local state
    mkdir -p "${TRAY_ICON_DIR}"
    for state in "${TRAY_STATES[@]}"; do
        render_png "${ICON_DIR}/tray-${state}.svg" "${TRAY_ICON_SIZE}" "${TRAY_ICON_DIR}/${state}.png"
    done

    echo "generated ${MAC_ICON}, ${WINDOWS_ICON} and ${TRAY_ICON_DIR}/*.png" >&2
}

main "$@"
