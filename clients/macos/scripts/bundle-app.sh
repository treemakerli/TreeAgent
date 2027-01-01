#!/usr/bin/env bash
# 把 SwiftPM 产物组装成 TreeAgent.app。
# 默认不内置 treeagent（开发期用 TREEAGENT_BIN 或 ~/GithubProjects/TreeAgent/treeagent）；
# 加 --bundle-agent 时按 TreeAgent.version 构建并内置到 Contents/Resources/treeagent（CI / 发布包用）。
set -euo pipefail
cd "$(dirname "$0")/.."

BUNDLE_AGENT=0
for arg in "$@"; do
  case "$arg" in
    --bundle-agent) BUNDLE_AGENT=1 ;;
    -h|--help)
      echo "用法: $0 [--bundle-agent]"
      exit 0
      ;;
    *)
      echo "未知参数: $arg" >&2
      exit 2
      ;;
  esac
done

CONFIG="${CONFIG:-release}"
APP_DIR="build/TreeAgent.app"

echo "编译 Swift 壳子 ($CONFIG) …"
swift build -c "$CONFIG" --product TreeAgentDesktop
BIN_DIR="$(swift build -c "$CONFIG" --show-bin-path)"

rm -rf "$APP_DIR"
mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"
cp "$BIN_DIR/TreeAgentDesktop" "$APP_DIR/Contents/MacOS/TreeAgentDesktop"
cp scripts/Info.plist "$APP_DIR/Contents/Info.plist"

if [[ "$BUNDLE_AGENT" == "1" ]]; then
  ./scripts/build-treeagent.sh "$APP_DIR/Contents/Resources/treeagent"
fi

SIGN_IDENTITY="${SIGN_IDENTITY:--}"
if [[ -f "$APP_DIR/Contents/Resources/treeagent" ]]; then
  echo "签名内置 treeagent ($SIGN_IDENTITY) …"
  codesign --force --sign "$SIGN_IDENTITY" "$APP_DIR/Contents/Resources/treeagent"
fi
echo "签名 App ($SIGN_IDENTITY) …"
codesign --force --sign "$SIGN_IDENTITY" "$APP_DIR"

echo "已生成: $APP_DIR"
if [[ "$BUNDLE_AGENT" != "1" ]]; then
  echo "提示：这是未内置 agent 的开发包，运行时需设置 TREEAGENT_BIN 或存在 ~/GithubProjects/TreeAgent/treeagent"
fi
