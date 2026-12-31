# 客户端协议

图形客户端不链接 TreeAgent 的代码，也不读它的数据库，只做一件事：把 `treeagent acp` 作为子进程启动，通过 stdin/stdout 交换 JSON。

协议采用 [ACP（Agent Client Protocol）](https://agentclientprotocol.com) 版本 1，所以现成的 ACP 客户端也能直接连接。本文只写 TreeAgent 实现了哪些、怎么实现的，字段的完整定义以[官方 schema](https://github.com/agentclientprotocol/agent-client-protocol/blob/main/schema/v1/schema.json) 为准。

## 启动

```bash
treeagent acp                  # 选项写在 acp 前面
treeagent -max-steps 50 -y acp
```

- `-max-steps`、`-y` 有效；`-p`、`-s`、`-C`、`-model` 不能用，任务、会话、工作目录和模型由客户端指定（模型通过下文「模型与配置项」切换）。
- `-y` 会跳过所有权限请求，直接执行命令和修改文件。
- 配置有问题时进程以退出码 2 结束，原因在 stderr。
- 结束方式：关闭 stdin，或发送 SIGTERM。两种方式都会先中断正在执行的命令。

## 消息格式

UTF-8，一行一条 [JSON-RPC 2.0](https://www.jsonrpc.org/specification) 消息，消息内部没有换行。stdout 只有协议消息，其他文字都在 stderr。

| 类型 | 特征 | 例子 |
|---|---|---|
| 请求 | 有 `method` 和 `id`，对方必须回复 | `session/prompt` |
| 通知 | 有 `method`，没有 `id` | `session/update` |
| 回复 | 没有 `method`，`id` 与请求相同，带 `result` 或 `error` | |

两边都可以发请求：任务由客户端发起，权限请求由 TreeAgent 发起。两边的 `id` 各自编号，互不相关。

## 一次完整的交互

`→` 是客户端发出的，`←` 是 TreeAgent 发出的。

```
→ {"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}
← {"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true,"sessionCapabilities":{"list":{}}},...}}

→ {"jsonrpc":"2.0","id":2,"method":"session/new","params":{"cwd":"/work/demo","mcpServers":[]}}
← {"jsonrpc":"2.0","id":2,"result":{"sessionId":"6ec4042e","configOptions":[{"id":"model","name":"模型","category":"model","type":"select","currentValue":"default","options":[{"value":"default","name":"default（copilot/deepseek-v4.1-flash-ioa）"}]}]}}

→ {"jsonrpc":"2.0","id":3,"method":"session/prompt","params":{"sessionId":"6ec4042e","prompt":[{"type":"text","text":"跑一下测试"}]}}
← {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"6ec4042e","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"好的"}}}}
← {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"6ec4042e","update":{"sessionUpdate":"tool_call","toolCallId":"call_1","title":"go test ./...","name":"bash","kind":"execute","status":"pending","rawInput":{"command":"go test ./..."}}}}

← {"jsonrpc":"2.0","id":1,"method":"session/request_permission","params":{"sessionId":"6ec4042e","toolCall":{"toolCallId":"call_1",...},"options":[{"optionId":"allow","name":"允许","kind":"allow_once"},{"optionId":"reject","name":"拒绝","kind":"reject_once"}]}}
→ {"jsonrpc":"2.0","id":1,"result":{"outcome":{"outcome":"selected","optionId":"allow"}}}

← ...tool_call_update，status 变为 in_progress
← ...tool_call_update，status 变为 completed，content 是命令输出
← ...agent_message_chunk，模型的总结
← {"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn","_meta":{"treeagent":{"traceId":"3f9a2c1d7b8e4f60a5d2c9e1b4f7a8d3","steps":2,"toolCalls":1,"tokens":2310,"promptTokens":2250,"completionTokens":60,"cacheHitTokens":1024,"cacheMissTokens":1226,"reasoningTokens":18,"credit":0.02,"ttftMs":820,"throughput":240.0,"wallMs":5120,"contextBuildMs":30,"llmMs":3200,"toolMs":1600,"approvalMs":250,"overheadMs":40}}}}
```

## 客户端可以调用的方法

| 方法 | 作用 | 说明 |
|---|---|---|
| `initialize` | 握手 | 始终回复版本 1 |
| `session/new` | 新建会话 | `cwd` 必须是存在的绝对路径。发出第一个任务后才会保存，没用过的会话不会留下记录 |
| `session/list` | 历史会话 | 可以用 `cwd` 过滤。一次返回全部，新的在前 |
| `session/load` | 打开历史会话 | 先用 `session/update` 重放全部历史，再回复。`cwd` 必须与原来相同 |
| `session/prompt` | 执行任务 | 任务结束才回复。同一会话一次只能执行一个，不同会话可以并行 |
| `session/cancel` | 中断任务 | 通知，没有回复。对应的 `session/prompt` 会以 `cancelled` 结束 |
| `session/stats` | 单轮统计 | 查询一次已结束任务的统计，参数是 `sessionId` 和 `traceId`，见「单轮统计」 |
| `session/set_config_option` | 切换会话模型 | `configId` 为 `model`，见「模型与配置项」 |
| `_treeagent/models/*` | 管理模型别名 | 扩展方法，见「扩展方法」 |
| `_treeagent/keys/*` | 管理接口密钥 | 扩展方法，不返回明文 |

`prompt` 支持 `text` 和 `resource_link`。后者只把文件路径告诉模型，由模型自己读。

## 工具调用

| 工具 | `kind` | `title` | `content` |
|---|---|---|---|
| `read` | `read` | `read` 加路径 | 文件内容 |
| `write` | `edit` | `write` 加路径 | diff，`oldText` 是覆盖前的内容，新文件没有这个字段 |
| `edit` | `edit` | `edit` 加路径 | diff，只包含被替换的片段 |
| `bash` | `execute` | 完整命令 | 退出码和输出 |

状态变化：

```
需要确认：pending → in_progress → completed / failed
不需要：            in_progress → completed / failed
被拒绝：  pending                → failed
```

- `tool_call_update` 只带变化的字段。带了 `content` 时整体替换之前的，不带则保持不变。
- 命令的退出码非零不算 `failed`，它是交给模型判断的正常信息。
- 重放历史时，`write` 没有 diff，因为覆盖前的内容没有保存；完整参数仍在 `rawInput` 里。
- 只有明确选择 `allow` 才会执行，其他任何回答都算拒绝。

## 任务怎样结束

`internal/agent` 用同一组值描述结束原因，命令行再把它转成 `-p` 模式的退出码：

| 情况 | `session/prompt` 的回复 | `-p` 退出码 |
|---|---|---|
| 模型正常答完 | `end_turn` | 0 |
| 故障，如模型接口报错 | `error` | 1 |
| 参数或配置错误 | `error`，或进程直接退出 | 2 |
| 请求模型的次数达到 `-max-steps` | `max_turn_requests` | 3 |
| 回答达到长度上限 | `max_tokens` | 4 |
| 用户中断 | `cancelled` | 130 |

退出码 0 只表示 agent 正常结束，不代表任务做对了。

`_meta.treeagent` 是 TreeAgent 自己加的统计。`traceId` 是本次任务的标识，32 位十六进制，对应数据库 `runs` 表的主键，详见下一节「标识与耗时单元」。其余是：请求模型的次数 `steps`、工具调用次数 `toolCalls`、token 总数 `tokens`，以及按每次请求累加的输入 `promptTokens`、输出 `completionTokens`、其中属于推理的 `reasoningTokens`、输入中命中/未命中缓存的 `cacheHitTokens`、`cacheMissTokens`、接口返回的 `credit`。接口不返回缓存字段时命中数为 0，未命中数等于输入数；命中率用 `cacheHitTokens / (cacheHitTokens + cacheMissTokens)` 计算。`ttftMs` 是每步首包耗时均值，`throughput` 是去掉首包后的输出速度（token/秒）。`wallMs` 是任务总耗时，按阶段拆成 `contextBuildMs`（加锁重读历史、拼 system/历史/tools）、`llmMs`（含失败的请求）、`toolMs`（不含等待确认）、`approvalMs`（等待用户确认）和 `overheadMs`（未归类），五项合计约等于 `wallMs`（各阶段分别取整到毫秒）。以后新增字段不会删改已有字段，客户端应忽略不认识的字段。

错误码：

| 代码 | 含义 |
|---|---|
| -32700 | 不是合法的 JSON |
| -32600 | 会话正在执行任务，或要查询的任务还没结束 |
| -32601 | 不支持的方法 |
| -32602 | 参数有误 |
| -32603 | 执行失败，如模型接口报错 |
| -32002 | 会话、任务不存在，或会话没有打开 |

## 标识与耗时单元

| 标识 | 长度 | 含义 |
|---|---|---|
| `sessionId` | 8 位十六进制 | 一次会话，对应 `sessions.id` |
| `traceId` | 32 位十六进制 | 一次任务（一条 `session/prompt`），对应 `runs.trace_id`，也是 trace 的根 |
| `spanId` | 16 位十六进制 | 一个耗时单元，对应 `spans.span_id` |

数据都保存在 `~/.treeagent/treeagent.db`。一次任务的时间线记在 `spans` 表，按 `offset_ms`（相对任务开始的毫秒数）排序就是瀑布图：

```
run                    任务根 span，offset 为 0，耗时等于 wallMs
├── context_build      加锁、重读历史、写入用户消息
└── step               每一轮：从准备上下文到工具执行完
    ├── context_build  拼 system prompt、历史和 tools
    ├── llm            一次模型请求，耗时含失败的请求
    ├── approval       等待用户确认，只有对有副作用的工具才有
    └── tool           每次工具调用；被拒绝或没有执行的耗时为 0
```

- 每个 span 有 `kind`、`name`（`llm` 是模型快照 `provider/model`，`tool`、`approval` 是工具名，其余同 `kind`）、`started_at`、`offset_ms`、`duration_ms` 和 `status`（`ok` | `error` | `cancelled`）。
- `api_turns.span_id` 指向对应的 `llm` span，`tool_calls.span_id` 指向对应的 `tool` span。模型生成的 `call_id` 只是工具调用的属性，不是 span 标识。
- 正常结束、`max_tokens`、`max_turn_requests` 的根 span 是 `ok`，用户中断是 `cancelled`，故障是 `error`。
- 重放历史（`session/load`）时，每条 `session/update` 的 `update` 对象带 `_meta.treeagent.traceId`，标出这条消息属于哪次任务：
  `{"sessionUpdate":"user_message_chunk","content":{...},"_meta":{"treeagent":{"traceId":"d096f210…"}}}`。
  没有对应任务的消息不带 `_meta`。实时的任务 update 不带，`traceId` 在 `session/prompt` 回复里。

## 单轮统计

`session/stats` 查询一次已结束任务的统计。`traceId` 必须属于 `sessionId`，不要求会话已经打开。

```
→ {"jsonrpc":"2.0","id":5,"method":"session/stats","params":{"sessionId":"72155b93","traceId":"d096f21034fac06bb9be23aa4c48d0f2"}}
← {"jsonrpc":"2.0","id":5,"result":{
    "traceId":"d096f21034fac06bb9be23aa4c48d0f2","sessionId":"72155b93","model":"copilot/deepseek-v4.1-flash-ioa",
    "startedAt":"2026-12-31T10:12:00.000Z","finishedAt":"2026-12-31T10:12:02.392Z","stopReason":"end_turn","status":"ok",
    "steps":2,"toolCalls":1,"tokens":2054,"promptTokens":1931,"completionTokens":123,
    "cacheHitTokens":1536,"cacheMissTokens":395,"reasoningTokens":0,"credit":0.02,
    "ttftMs":984,"throughput":293.6,"wallMs":2392,"contextBuildMs":1,"llmMs":2387,"toolMs":0,"approvalMs":0,"overheadMs":4,
    "rounds":[
      {"index":1,"spanId":"57a12f49…","latencyMs":1379,"ttftMs":1283,"promptTokens":921,"completionTokens":20,"totalTokens":941,"cacheHitTokens":640,"cacheMissTokens":281,"reasoningTokens":0,"credit":0.01,"finishReason":"tool_calls"},
      {"index":2,"spanId":"e14c5f54…","latencyMs":1009,"ttftMs":685,"promptTokens":1010,"completionTokens":103,"totalTokens":1113,"cacheHitTokens":896,"cacheMissTokens":114,"reasoningTokens":0,"credit":0.01,"finishReason":"stop"}],
    "tools":[{"name":"read","calls":1,"errors":0,"totalMs":0.54,"avgMs":0.54,"maxMs":0.54}],
    "spans":[
      {"spanId":"66024158…","parentSpanId":null,"kind":"run","name":"run","offsetMs":0,"durationMs":2392.65,"status":"ok"},
      {"spanId":"51cc8343…","parentSpanId":"66024158…","kind":"step","name":"step","offsetMs":1.82,"durationMs":1380.7,"status":"ok"}]}}
```

| 字段 | 说明 |
|---|---|
| `traceId, sessionId, model, startedAt, finishedAt, stopReason, status` | 任务信息。`model` 是会话保存的模型快照 `provider/model`；`status` 是根 span 的状态 |
| 汇总字段 | 与 `_meta.treeagent` 的 17 个统计字段同名同义。由落库数据现算（整毫秒），与 prompt 回复里的值可能差 1ms 量级 |
| `rounds[]` | 每次模型请求一条：`index` 从 1 开始，`spanId` 是对应的 llm span，其余是这次请求的耗时、token、`credit` 和 `finishReason` |
| `tools[]` | 按工具名聚合，按首次调用顺序：`calls`、`errors`（状态不是 `ok` 的调用，含被拒绝和中断）、`totalMs`、`avgMs`、`maxMs`（毫秒，带小数） |
| `spans[]` | 整条时间线，按 `offsetMs` 升序，字段同 spans 表；根 span 的 `parentSpanId` 为 `null` |

出错时：缺参数 `-32602`；任务不存在或不属于该会话 `-32002`；任务还没结束（进程异常退出没来得及收尾）`-32600`；读库失败 `-32603`。

## 模型与配置项

模型别名和密钥保存在 `~/.treeagent/config.json`（格式见 README），客户端不需要直接读写这个文件。会话只记录解析后的快照：`sessions.model` 是 `provider/model`，`sessions.model_params` 是 `{"thinking":"...","effort":"..."}`，没有显式参数时为空。新建会话使用当前配置的 `default_model`；恢复会话沿用会话里保存的快照。

`session/new` 和 `session/load` 的回复都带 `configOptions`，目前只有 `model` 一个下拉项：

```json
{"configOptions":[{
  "id":"model","name":"模型","category":"model","type":"select","currentValue":"default",
  "options":[
    {"value":"default","name":"default（copilot/deepseek-v4.1-flash-ioa）"},
    {"value":"reviewer","name":"reviewer（deepseek/deepseek-v4-pro · thinking=enabled, effort=high）"}
  ]}]}
```

- `options[].value` 是模型别名。`currentValue` 是与会话快照（模型和参数都相同）匹配的别名；匹配不上时把会话快照本身合成一个选项，此时 `value` 是 `provider/model`。
- 切换用 `session/set_config_option`：

```
→ {"jsonrpc":"2.0","id":4,"method":"session/set_config_option","params":{"sessionId":"6ec4042e","configId":"model","value":"reviewer"}}
← {"jsonrpc":"2.0","id":4,"result":{"configOptions":[{"id":"model","name":"模型","category":"model","type":"select","currentValue":"reviewer","options":[...]}]}}
```

  `value` 是字符串（别名或 `provider/model` 快照），按 ACP schema 的标准写法；同时兼容 `{"type":"select","value":"reviewer"}` 对象写法，`type` 可省略。修改立即写入会话库，下一轮任务生效（正在执行的那一轮仍用旧模型）。会话正在执行任务返回 `-32600`，会话没打开返回 `-32002`，`configId` 不支持、别名不存在或参数不合法返回 `-32602`。
- 别名表变化后，TreeAgent 会给每个已打开的会话发 `session/update`：

```
← {"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"6ec4042e","update":{"sessionUpdate":"config_option_update","configOptions":[...]}}}
```

  客户端收到后整体替换下拉项和当前值即可。

### 扩展方法

以下方法以 `_treeagent/` 开头，是 TreeAgent 自己的扩展，参数和返回都是 camelCase JSON。出错统一返回 `-32602`（参数或配置有误）或 `-32603`（读写配置文件失败）。

| 方法 | 参数 | 返回 |
|---|---|---|
| `_treeagent/models/list` | 无 | 模型别名列表 |
| `_treeagent/models/set` | `{"alias","provider","model","thinking"?,"effort"?}` | 同 list，并推 `config_option_update` |
| `_treeagent/models/delete` | `{"alias"}` | 同 list，并推 `config_option_update` |
| `_treeagent/models/set_default` | `{"alias"}` | 同 list，并推 `config_option_update` |
| `_treeagent/keys/list` | 无 | 各接口密钥是否已设置 |
| `_treeagent/keys/set` | `{"provider","key"}` | 同 keys/list |

模型别名列表：

```json
{"defaultModel":"default","models":[
  {"alias":"default","provider":"copilot","model":"deepseek-v4.1-flash-ioa","default":true},
  {"alias":"reviewer","provider":"deepseek","model":"deepseek-v4-pro","thinking":"enabled","effort":"high","default":false}]}
```

`models/set` 的 `thinking` 可选 `enabled` / `disabled`，`effort` 可选 `low` / `high` / `max`，只有 `deepseek` 支持；`thinking` 为 `disabled` 时不能带 `effort`。`models/delete` 不能删 `default_model` 指向的别名。`models/set_default` 只改默认指向，不改别名本身的内容。

密钥列表：

```json
{"keys":[
  {"provider":"copilot","env":"COPILOT_API_KEY","source":""},
  {"provider":"deepseek","env":"DEEPSEEK_API_KEY","source":"config"}]}
```

`source` 为 `env`（固定环境变量）、`config`（config.json 的 `keys`）或空（未设置），任何返回都不含明文密钥。`keys/set` 的 `key` 为空字符串时删除 `config.json` 里的项；固定环境变量始终优先于配置文件。

## 与命令行共用会话

客户端和命令行读写同一份会话。执行任务期间会话被锁定，另一边此时发任务会报错；任务结束后即可换另一边继续，并能看到最新历史。

客户端已经打开的界面不会自动出现命令行里新增的消息，需要重新 `session/load`。

## 写客户端时要注意

- **忽略不认识的内容。** 以后会增加新的 `sessionUpdate` 类型和字段，遇到时跳过，不要报错。
- **补全 PATH。** 从 Finder 启动的 App 拿到的 PATH 很短，模型可能找不到 `go`、`node`，启动子进程时要设置好环境变量。
- **持续读 stdout。** 管道写满后 TreeAgent 会停下来等待。

## 尚未支持

- MCP。ACP 要求 agent 支持 stdio 方式的 MCP 服务，所以目前不算完全合规。客户端传来 MCP 配置时 `session/new` 会报错，而不是悄悄忽略。
- 图片和音频输入、“始终允许”选项、子 agent、上下文压缩。

## 接入现成的客户端

[Zed](https://zed.dev/docs/ai/external-agents) 的 `settings.json`：

```json
{
  "agent_servers": {
    "TreeAgent": { "type": "custom", "command": "/绝对路径/treeagent", "args": ["acp"] }
  }
}
```

[JetBrains](https://www.jetbrains.com/help/ai-assistant/acp.html) 的 `~/.jetbrains/acp.json`：

```json
{
  "agent_servers": {
    "TreeAgent": { "command": "/绝对路径/treeagent", "args": ["acp"] }
  }
}
```

命令行客户端 [acpx](https://www.npmjs.com/package/acpx)，适合快速检查：

```bash
npx acpx --approve-all --agent "/绝对路径/treeagent acp" exec "介绍一下这个项目"
```
