#!/usr/bin/env bash
# 从本仓库根目录构建 treeagent 可执行文件，供客户端内置（发布期 / CI 用）。
# 本地也可以用 TREEAGENT_GOARCH 指定目标架构。
set -euo pipefail
cd "$(dirname "$0")/.."

REPO_ROOT="$(cd ../.. && pwd)"
OUT="${1:-build/treeagent}"
OUT_DIR="$(dirname "$OUT")"
mkdir -p "$OUT_DIR"
OUT_ABS="$(cd "$OUT_DIR" && pwd)/$(basename "$OUT")"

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

COMMIT="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo unknown)"
echo "构建 treeagent ($COMMIT, darwin/$GOARCH) …"
(
  cd "$REPO_ROOT"
  CGO_ENABLED=0 GOOS=darwin GOARCH="$GOARCH" \
    go build -trimpath -ldflags "-s -w" -o "$OUT_ABS" .
)
chmod +x "$OUT_ABS"
echo "已生成 ${OUT_ABS} （来源：${REPO_ROOT} @ ${COMMIT}）"
