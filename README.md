# TreeAgent

用 Go 写的最小 coding agent。除了 SQLite 驱动，其余只用标准库。支持 macOS 和 Linux。

核心是一个循环：把全部历史发给模型，模型要用工具就在本地执行并把结果交回去，直到模型不再调用工具。

## 配置

需要一个支持流式输出和工具调用的 OpenAI 兼容接口。三个变量都可以用环境变量设置，也可以写进 `~/.treeagent/env`，环境变量优先：

```bash
mkdir -p ~/.treeagent
cp .env.example ~/.treeagent/env
chmod 600 ~/.treeagent/env   # 权限过宽时程序会拒绝启动
```

密钥不要写进仓库里的任何文件。

## 使用

```bash
go build -o treeagent .

./treeagent                          # 交互模式
./treeagent -C ~/some/repo -p "修好失败的测试"
./treeagent sessions                 # 列出历史会话
./treeagent -s <会话 ID>              # 接着聊
./treeagent acp                      # 供图形客户端调用
```

`write`、`edit`、`bash` 默认逐次确认，`-y` 跳过确认。

`-p` 模式的退出码：0 正常答完，1 故障，2 参数或配置错误，3 步数用完，4 回答被截断，130 用户中断。

## 图形客户端

`treeagent acp` 通过 stdin/stdout 提供 [ACP](https://agentclientprotocol.com) 协议，Zed、JetBrains 等支持 ACP 的客户端可以直接接入。协议说明和接入配置见 [docs/protocol.md](docs/protocol.md)。

## 代码结构

基础讲解见 [docs/agent-loop.html](docs/agent-loop.html)，ACP 改动讲解见 [docs/acp.html](docs/acp.html)，下载后用浏览器打开。

| 路径 | 职责 |
|---|---|
| `main.go` | 命令行、交互、执行前确认 |
| `internal/agent` | 主循环和 system prompt |
| `internal/acp` | 图形客户端协议 |
| `internal/tools` | `read` / `write` / `edit` / `bash` |
| `internal/llm` | 模型接口：SSE 解析、重试、超时 |
| `internal/session` | 会话存储，表结构见 `schema.sql` |
| `internal/config` | 配置加载 |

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

没有沙箱。工具以当前用户的权限运行，可以访问工作目录以外的文件，包括 `~/.treeagent/env`。
`bash` 的子进程环境里去掉了 API key，但这不能防止命令主动去读配置文件。
只在信任的目录里使用 `-y`。

## 测试

```bash
go test -race ./...
```
