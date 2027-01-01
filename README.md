# TreeAgent

用 Go 写的最小 coding agent。除了 SQLite 驱动，其余只用标准库。支持 macOS 和 Linux。

核心是一个循环：把全部历史发给模型，模型要用工具就在本地执行并把结果交回去，直到模型不再调用工具。

## 仓库结构

| 路径 | 职责 |
|---|---|
| 根目录（`main.go`、`internal/`） | TreeAgent 本体，不依赖任何客户端 |
| `clients/<平台>` | 给 TreeAgent 定制的图形客户端，只通过 ACP 协议调用 `treeagent acp`，不链接 Go 代码 |
| `docs/` | 协议与实现说明 |

现有的客户端：

- `clients/macos`：macOS 图形客户端（SwiftUI），见 [clients/macos/README.md](clients/macos/README.md)。

新增客户端时按同样原则放 `clients/<平台>`，本体和已有客户端不受影响。

## 配置

配置只有一个文件 `~/.treeagent/config.json`，首次运行自动创建（权限 0600，权限过宽时程序会拒绝启动）：

```json
{
  "default_model": "default",
  "models": {
    "default": { "provider": "copilot", "model": "deepseek-v4.1-flash-ioa" }
  },
  "keys": {}
}
```

内置两个接口，地址固定：

| provider | 地址 | 密钥环境变量 | thinking / effort |
|---|---|---|---|
| `copilot` | `https://copilot.tencent.com/v2` | `COPILOT_API_KEY` | 不支持 |
| `deepseek` | `https://api.deepseek.com` | `DEEPSEEK_API_KEY` | 支持 |

- `models` 是模型别名表，条目是 `{"provider", "model", "thinking"?, "effort"?}`。`thinking` 为 `enabled` / `disabled`，`effort` 为 `low` / `high` / `max`，留空表示用接口默认值；只有支持推理的接口可以配置。
- `default_model` 指向默认使用的别名，省略时按 `default`。
- `-model` 只认别名，不传用 `default_model`。
- 密钥优先读固定环境变量，其次读 `config.json` 的 `keys.<provider>`。
- 新会话把解析后的 `provider/model` 和参数快照写进 `sessions`，之后恢复会话沿用快照；会话中途切换模型从下一轮生效。

```bash
./treeagent models list
./treeagent models set reviewer --provider deepseek --model deepseek-v4-pro --thinking enabled --effort high
./treeagent models default reviewer
./treeagent models rm reviewer
./treeagent key set deepseek          # 从标准输入读取一行，不留在 shell 历史里
./treeagent key list                  # 只显示是否已设置和来源，不回显明文
```

密钥不要写进仓库里的任何文件。

## 使用

```bash
go build -o treeagent .

./treeagent                          # 交互模式
./treeagent -C ~/some/repo -p "修好失败的测试"
./treeagent -model reviewer -p "用 reviewer 别名执行"   # 不传用 default_model
./treeagent sessions                 # 列出历史会话
./treeagent models list              # 查看模型别名
./treeagent key list                 # 查看各接口的 key 是否已设置
./treeagent -s <会话 ID>              # 接着聊（沿用会话原来的模型）
./treeagent acp                      # 供图形客户端调用
```

`write`、`edit`、`bash` 默认逐次确认，`-y` 跳过确认。

`-p` 模式的退出码：0 正常答完，1 故障，2 参数或配置错误，3 步数用完，4 回答被截断，130 用户中断。

## 图形客户端

`treeagent acp` 通过 stdin/stdout 提供 [ACP](https://agentclientprotocol.com) 协议，Zed、JetBrains 等支持 ACP 的客户端可以直接接入。协议说明和接入配置见 [docs/protocol.md](docs/protocol.md)。

本仓的 `clients/macos` 是给 TreeAgent 定制的 macOS 客户端，内置 `treeagent` 可执行文件并默认连接它。

## 代码结构

基础讲解见 [docs/agent-loop.html](docs/agent-loop.html)，ACP 改动讲解见 [docs/acp.html](docs/acp.html)，下载后用浏览器打开。

| 路径 | 职责 |
|---|---|
| `main.go` | 命令行、交互、执行前确认 |
| `internal/agent` | 主循环和 system prompt |
| `internal/acp` | 图形客户端协议 |
| `internal/tools` | `read` / `write` / `edit` / `bash` |
| `internal/llm` | 模型接口：SSE 解析、重试、超时、按 provider 分发 |
| `internal/session` | 会话存储，表结构见 `schema.sql` |
| `internal/config` | 配置读写：模型别名、密钥 |

## 持久化

所有会话都在 `~/.treeagent/treeagent.db`，一个 SQLite 文件，四张表：

| 表 | 一行是什么 | 用途 |
|---|---|---|
| `sessions` | 一次会话 | 恢复会话时读取 |
| `messages` | 一条消息 | 恢复会话时读取，按 `seq` 排列就是发给模型的历史 |
| `tool_calls` | 一次工具调用 | 只用于查看 |
| `api_turns` | 一次模型请求的 token 和耗时 | 只用于查看 |

字段说明写在 [schema.sql](internal/session/schema.sql) 里。直接查看：

```bash
sqlite3 ~/.treeagent/treeagent.db .schema
sqlite3 -box ~/.treeagent/treeagent.db "SELECT seq, role, substr(content, 1, 60) AS content, tool_calls FROM messages WHERE session_id = '<会话 ID>' ORDER BY seq"
```

## 安全边界

没有沙箱。工具以当前用户的权限运行，可以访问工作目录以外的文件，包括 `~/.treeagent/config.json`。
`bash` 的子进程环境里去掉了各接口的密钥环境变量（`COPILOT_API_KEY`、`DEEPSEEK_API_KEY`），但这不能防止命令主动去读配置文件。
只在信任的目录里使用 `-y`。

## 测试

```bash
go test -race ./...
```

离线 ACP 冒烟单独执行（普通测试不包含 `smoke` 标签）：

```bash
go build -o treeagent .
TREEAGENT_BIN="$PWD/treeagent" go test -tags=smoke -count=1 -timeout=45s -v ./tests/smoke
```

测试通过标准输入输出驱动两次真实的 `treeagent acp` 进程，使用临时 HOME 和工作目录，不继承接口密钥。验证首次配置、握手、模型切换、空会话不落库，以及缺少密钥导致任务失败后，重启仍能恢复原模型快照和用户消息。`TREEAGENT_BIN` 必须指向已构建的可执行文件（绝对路径）。

离线场景 E2E 使用独立构建，不替代上述正式版冒烟：

```bash
go build -mod=readonly -tags=e2e -o treeagent-e2e .
TREEAGENT_BIN="$PWD/treeagent-e2e" go test -mod=readonly -tags=e2e -count=1 -timeout=120s -v ./tests/e2e/...
```

只有 `e2e` 构建读取测试进程分配的 `TREEAGENT_E2E_PORT`，使用虚拟密钥访问 `127.0.0.1`，缺少有效端口时直接报错。不要发布这个二进制。测试使用真实 ACP 子进程、HTTP/SSE、工具、临时文件和 SQLite；Fake LLM 逐轮核对消息、调用 ID 和工具结果，不评估模型自主决策。

`tests/e2e/scenarios_test.go` 包含 E01–E10：流式对话、读取、批准写入、拒绝写入、读取后编辑、等待审批时取消、500 重试、断流、步数上限、重启恢复。单独复现一个场景时，在 `go test` 命令里加 `-run '^TestE05_'`。
