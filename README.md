# TreeAgent Desktop

TreeAgent 的 macOS 图形壳子（SwiftUI + [swift-acp](https://github.com/wiedymi/swift-acp)）。

- 深度耦合 TreeAgent：不需要配置 agent，打开就是 TreeAgent。
- 只通过 ACP 协议（stdin/stdout 上的 JSON-RPC）通信，不链接 Go 代码、不直接读 `treeagent.db`；TreeAgent 仓库零改动。
- 主产品线仍是命令行 agent，这里只做可视化。

## 当前功能（v0.1）

- 启动 `treeagent acp`：优先 `TREEAGENT_BIN` → App 内置 `Contents/Resources/treeagent` → 开发目录 `~/GithubProjects/TreeAgent/treeagent`
- 会话列表、刷新、选择目录新建会话、加载历史会话（重放 `session/update`）
- 对话流：用户/助手文本分片合并、工具调用卡片（状态、参数、文本输出）
- 改动 diff：write/edit 的 `diff` 内容带新增/删除着色（LCS 行级 diff）
- 权限确认：写文件/编辑/执行命令时弹出卡片，允许 / 拒绝 / 中断任务
- 中断执行中任务；结束时显示原因和 `_meta.treeagent` 统计（步数、工具次数、tokens）
- 每轮对话右下方有「本轮统计」按钮：点击才调 `session/stats`，展开该轮的概览、耗时拆分、
  每次模型请求（rounds）、工具聚合（tools）和时间线（spans）；历史重放轮次同样可用
- 对话页顶部的模型下拉：展示当前会话的模型别名与 provider/model（来自 ACP `configOptions`），
  点击切换（`session/set_config_option`），执行中禁用；模型从下一轮任务开始生效
- 设置面板（侧边栏「设置」或 ⌘,）：模型别名管理（新增/编辑/删除/设为默认，可配 thinking / effort）
  与 API 密钥管理（只显示来源，不回显明文）；改动直接写 `~/.treeagent/config.json`，与命令行共用

## 目录结构

```
Sources/TreeAgentDesktopCore/   状态机与纯逻辑（可测试，不依赖 SwiftUI）
  AgentLocator.swift            查找 treeagent 的可执行文件
  AgentModel.swift              @MainActor ObservableObject，包住 swift-acp Client
  AgentUIDelegate.swift         权限等反向请求接回 UI
  ChatModels.swift              session/update → ChatItem 的归并逻辑、按轮切分
  PromptSummary.swift           prompt 回复 _meta 的一行摘要文案
  SessionStats.swift            traceId 提取、session/stats 模型与展示文案
  ModelConfig.swift             configOptions 解析、模型别名与 key 状态模型、_treeagent/* 参数
  LineDiff.swift                行级 diff（给 diff 着色）
Sources/TreeAgentDesktop/       SwiftUI 界面
  RoundStatsView.swift          「本轮统计」按钮与统计卡片
  SettingsView.swift            设置面板（模型别名 + API 密钥）
Tests/TreeAgentDesktopCoreTests 核心逻辑测试（不依赖 XCTest / Swift Testing）
Tests/Smoke/main.swift          对着真实 treeagent 进程的冒烟脚本
scripts/build-treeagent.sh      按 TreeAgent.version 构建 treeagent（发布期 / CI 用）
scripts/bundle-app.sh           组装 TreeAgent.app；--bundle-agent 时内置二进制
scripts/test.sh                 跑核心测试
TreeAgent.version               固定的 TreeAgent 仓库地址和 ref
.github/workflows/release.yml   CI：测试 → 构建 → 内置 treeagent → 打包 zip / 挂 Release
```

## 开发

要求：macOS 14+、Swift 6 工具链（只装 Command Line Tools 即可编译）、Go 1.25（构建 treeagent 时用）。

```bash
# 1. 跑核心逻辑测试
./scripts/test.sh

# 2. 组装开发包（不内置 agent，运行时查找 TREEAGENT_BIN 或开发目录）
./scripts/bundle-app.sh
TREEAGENT_BIN=~/GithubProjects/TreeAgent/treeagent open --env TREEAGENT_BIN="$HOME/GithubProjects/TreeAgent/treeagent" build/TreeAgent.app

# 3. 组装内置 agent 的包（本地验证 CI 路径）
./scripts/bundle-app.sh --bundle-agent
open build/TreeAgent.app
```

调试时常用环境变量：

- `TREEAGENT_BIN`：覆盖 agent 可执行文件路径（优先级最高）
- `TREEAGENT_DESKTOP_OPEN_SESSION=<sessionId>`：启动后直接打开指定会话
- `SHELL=/bin/sh`：在无交互终端的自动化环境（CI、脚本）里跑冒烟时建议加上，避免 swift-acp 启动 login shell 时卡住

冒烟脚本（对着真实进程，验证启动 / initialize / 新建会话 / 重放历史 / 本轮统计）：

```bash
SHELL=/bin/sh TREEAGENT_BIN="$PWD/build/TreeAgent.app/Contents/Resources/treeagent" swift run TreeAgentSmoke
# 重放指定历史会话
SHELL=/bin/sh TREEAGENT_BIN=... TREEAGENT_SMOKE_SESSION=<sessionId> swift run TreeAgentSmoke
# 真实发一条 prompt，自动同意一次 write 权限并检查文件生成（会调用模型）
SHELL=/bin/sh TREEAGENT_BIN=... TREEAGENT_SMOKE_PROMPT=1 swift run TreeAgentSmoke
```

## 内置二进制方案

内置只发生在**发布期（CI / 打发布包）**，开发构建不拷二进制：

1. `TreeAgent.version` 固定 `repo` 和 `ref`（分支 / tag / commit）。
2. `scripts/build-treeagent.sh` 拉取该 ref，用 `CGO_ENABLED=0` 交叉编译（modernc SQLite 纯 Go，无需 cgo），输出到指定路径。
3. `scripts/bundle-app.sh --bundle-agent` 把它放进 `TreeAgent.app/Contents/Resources/treeagent`，先签内置二进制再签 App（本地默认 ad-hoc）。
4. 壳子启动时 `AgentLocator` 按优先级找到它并执行 `treeagent acp`。

CI（`.github/workflows/release.yml`）：

- push `v*` tag 或手动 `workflow_dispatch` 触发；手动触发可用 `treeagent_ref` 覆盖版本 pin。
- 流程：`./scripts/test.sh` → `bundle-app.sh --bundle-agent` → 冒烟 → 打 zip（`TreeAgent-<version>-<arch>.zip`）→ tag 时挂到 GitHub Release。
- 产物架构跟随 runner（arm64 / x86_64 单架构，不是 universal）；使用 ad-hoc 签名，未做 Developer ID 签名和公证，其他 Mac 首次打开需右键打开或自行去隔离属性。
- 没有开启 App Sandbox（TreeAgent 要读写 `~/.treeagent`、项目目录并联网调用模型，沙箱下会被拦）。

## 协议约定

- 一次 `session/prompt` 在 TreeAgent 内部可能包含多轮模型/工具轮，壳子只看到流式的 `session/update` 和最后的 `stopReason`。
- 启动会话固定传 `mcpServers: []`（TreeAgent 暂不支持 MCP）。
- 权限确认：只有回复 `outcome: "selected"` 且 `optionId: "allow"` 才执行；中断任务时壳子回 `cancelled` 并发送 `session/cancel`。
- `session/load` 会先重放历史再回复，壳子先清空当前对话，再接收 `user_message_chunk` / `agent_message_chunk` / `tool_call` 重放。
- 每轮的 `traceId`：历史重放时来自每条 `session/update` 里 `update._meta.treeagent.traceId`（swift-acp 的 `SessionUpdate` 会丢掉 update 内的 `_meta`，壳子用 `ReplayedUpdate` 自己解出来并记到该轮 user 消息上）；实时任务时 update 不带，等 `session/prompt` 回复后从回复的 `_meta.treeagent.traceId` 回填到当前轮。旧版 TreeAgent 写的会话没有 traceId，不显示「本轮统计」按钮。
- 「本轮统计」点击时才发 `session/stats`（参数 `sessionId` + `traceId`），按 traceId 缓存结果，再点一次收起；失败时在按钮下方显示错误，再点会重试。
- 壳子声明不支持文件系统和终端委托能力（`fs=false, terminal=false`），TreeAgent 自带工具，不会回调这两类请求。
- 模型配置项：`session/new` 与 `session/load` 返回 `configOptions`（目前只有 `id=model` 的 select，选项是模型别名，当前值是别名或 `provider/model` 快照）。切换调 `session/set_config_option`；TreeAgent 在别名表变化时给已打开会话推 `config_option_update`，壳子收到后直接替换下拉选项。
- 设置面板走 TreeAgent 的扩展方法：`_treeagent/models/list|set|delete|set_default` 和 `_treeagent/keys/list|set`；返回值只带别名参数和密钥来源（`env` / `config` / 空），不含密钥明文。provider 是 TreeAgent 内置的，壳子不提供增删。
- 详细协议说明见 TreeAgent 仓库 `docs/protocol.md`。

## 已知限制 / 后续

- 文本只做纯文本展示，没有 Markdown 渲染和代码高亮。
- 同一时间只支持一个会话执行任务；没有多窗口并行。
- agent 进程异常退出后不会自动重启，需要重开 App。
- swift-acp 在 `launch` 时会同步执行用户的 login shell 加载环境变量；如果 shell 配置很慢或异常，启动可能被拖住（上游行为）。
- 未做签名 / 公证流程，CI 产物仅 arm64 或 x86_64 单架构。
- `TreeAgent.version` 固定在 TreeAgent main 的 commit 上（当前依赖 `session/stats`、重放 update 带 traceId、`configOptions` / `session/set_config_option` 和 `_treeagent/*` 扩展方法）；升级时改 ref 后重新打包。
