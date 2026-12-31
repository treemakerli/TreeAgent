#!/usr/bin/env bash
# 按 TreeAgent.version 固定的 repo/ref 构建 treeagent 可执行文件。
# 发布期 / CI 用；本地也可以用 TREEAGENT_REF=dev/acp 临时覆盖。
set -euo pipefail
cd "$(dirname "$0")/.."

OUT="${1:-build/treeagent}"
OUT_DIR="$(dirname "$OUT")"
mkdir -p "$OUT_DIR"
OUT_ABS="$(cd "$OUT_DIR" && pwd)/$(basename "$OUT")"

VERSION_FILE="TreeAgent.version"
repo="${TREEAGENT_REPO:-$(sed -n 's/^repo=//p' "$VERSION_FILE")}"
ref="${TREEAGENT_REF:-$(sed -n 's/^ref=//p' "$VERSION_FILE")}"
if [[ -z "$repo" || -z "$ref" ]]; then
  echo "错误：$VERSION_FILE 缺少 repo 或 ref" >&2
  exit 1
fi

HOST_ARCH="$(uname -m)"
case "$HOST_ARCH" in
  arm64) DEFAULT_GOARCH=arm64 ;;
  x86_64) DEFAULT_GOARCH=amd64 ;;
  *) DEFAULT_GOARCH="$HOST_ARCH" ;;
esac
GOARCH="${TREEAGENT_GOARCH:-$DEFAULT_GOARCH}"

if ! command -v go >/dev/null 2>&1; then
  echo "错误：找不到 go，无法构建 treeagent" >&2
  exit 1
fi

SRC_DIR=".build/treeagent-src"
if [[ ! -d "$SRC_DIR/.git" ]]; then
  rm -rf "$SRC_DIR"
  git init -q "$SRC_DIR"
fi
git -C "$SRC_DIR" remote get-url origin >/dev/null 2>&1 \
  && git -C "$SRC_DIR" remote set-url origin "$repo" \
  || git -C "$SRC_DIR" remote add origin "$repo"

echo "拉取 TreeAgent $ref …"
if git -C "$SRC_DIR" fetch --depth 1 origin "$ref"; then
  git -C "$SRC_DIR" checkout -q --detach FETCH_HEAD
else
  git -C "$SRC_DIR" fetch origin
  git -C "$SRC_DIR" checkout -q --detach "$ref"
fi

COMMIT="$(git -C "$SRC_DIR" rev-parse --short HEAD)"
echo "构建 treeagent ($COMMIT, darwin/$GOARCH) …"
(
  cd "$SRC_DIR"
  CGO_ENABLED=0 GOOS=darwin GOARCH="$GOARCH" \
    go build -trimpath -ldflags "-s -w" -o "$OUT_ABS" .
)
chmod +x "$OUT_ABS"
echo "已生成 ${OUT_ABS} （来源：${repo} @ ${ref}）"
