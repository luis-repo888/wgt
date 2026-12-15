#!/usr/bin/env bash
# 根据最近的 vX.Y.Z tag 计算构建版本号，打印到 stdout，供 Makefile 和 build-pkg.sh 共用。
# 正好在 tag 上且没有未提交改动时是正式版本（0.1.1）；否则是下一个补丁号的开发版
# （0.1.2-dev.5，5 为 tag 之后的提交数），开发版排序在上一个正式版之后、下一个正式版之前。
# 规则参考 git-describe-semver（https://github.com/choffmeister/git-describe-semver）。
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
readonly REPO_ROOT
readonly FALLBACK_VERSION="0.0.0-dev"
readonly DESCRIBE_PATTERN='^v([0-9]+)\.([0-9]+)\.([0-9]+)-([0-9]+)-g[0-9a-f]+(-dirty)?$'

main() {
    local describe

    # 不在 git 仓库或还没有 tag（例如源码压缩包）时，给出一个明显不是正式版的版本号。
    # 只认 vX.Y.Z 形式的 tag；--exclude '*-*' 跳过 v0.2.0-rc.1 这类预发布 tag，只以正式版为基线。
    if ! describe="$(git -C "${REPO_ROOT}" describe --tags --long --dirty --match 'v[0-9]*.[0-9]*.[0-9]*' --exclude '*-*' 2>/dev/null)"; then
        echo "${FALLBACK_VERSION}"
        return 0
    fi

    if [[ ! "${describe}" =~ ${DESCRIBE_PATTERN} ]]; then
        echo "unexpected git describe output: ${describe}" >&2
        return 1
    fi

    local major="${BASH_REMATCH[1]}"
    local minor="${BASH_REMATCH[2]}"
    local patch="${BASH_REMATCH[3]}"
    local commit_count="${BASH_REMATCH[4]}"
    local dirty_suffix="${BASH_REMATCH[5]}"

    if [[ "${commit_count}" == "0" && -z "${dirty_suffix}" ]]; then
        echo "${major}.${minor}.${patch}"
        return 0
    fi

    local version="${major}.${minor}.$((patch + 1))-dev.${commit_count}"
    if [[ -n "${dirty_suffix}" ]]; then
        version+=".dirty"
    fi
    echo "${version}"
}

main "$@"
