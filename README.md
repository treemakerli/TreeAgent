# TreeAgent

用 Go 写的最小 coding agent，只依赖标准库。支持 macOS 和 Linux。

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
```

`write`、`edit`、`bash` 默认逐次确认，`-y` 跳过确认。

## 代码结构

| 路径 | 职责 |
|---|---|
| `main.go` | 命令行、交互、执行前确认 |
| `internal/agent` | 主循环和 system prompt |
| `internal/tools` | `read` / `write` / `edit` / `bash` |
| `internal/llm` | 模型接口：SSE 解析、重试、超时 |
| `internal/session` | 会话存储，`~/.treeagent/sessions/*.jsonl` |
| `internal/config` | 配置加载 |

## 安全边界

没有沙箱。工具以当前用户的权限运行，可以访问工作目录以外的文件，包括 `~/.treeagent/env`。
`bash` 的子进程环境里去掉了 API key，但这不能防止命令主动去读配置文件。
只在信任的目录里使用 `-y`。

## 测试

```bash
go test -race ./...
```
