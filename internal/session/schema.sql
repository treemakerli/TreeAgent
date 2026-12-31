-- TreeAgent 持久化的全部内容。注释写在表内，sqlite3 里执行 .schema 也能看到。
--
-- 只有 sessions 和 messages 参与运行：恢复会话时读出来，拼成请求发给模型。
-- runs、spans、tool_calls 和 api_turns 只写不读，用来事后查看和统计，删掉也不影响继续对话。
--
-- 标识：session_id 8 位十六进制，一次会话一个；trace_id 32 位十六进制，一次任务（trace）一个，
-- 即 runs 表的主键；span_id 16 位十六进制，一个耗时单元一个。

CREATE TABLE IF NOT EXISTS sessions (
  -- 一次会话一行。model 和 model_params 建会话时写入，切换模型时更新，恢复会话时沿用
  id            TEXT PRIMARY KEY,  -- 8 位十六进制，即 -s 参数的值
  title         TEXT NOT NULL,     -- 第一个任务的前 60 个字
  model         TEXT NOT NULL,     -- 模型快照 provider/model，如 deepseek/deepseek-v4-pro
  model_params  TEXT,              -- 模型参数快照 JSON，如 {"thinking":"enabled","effort":"high"}；NULL 表示默认参数
  cwd           TEXT NOT NULL,     -- 工作目录，恢复会话时沿用
  system_prompt TEXT NOT NULL,     -- 每次请求都放在最前面，不在 messages 里重复
  created_at    TEXT NOT NULL      -- UTC 时间，下同
);

CREATE TABLE IF NOT EXISTS messages (
  -- 对话历史，一条消息一行。按 seq 读出来就是下次发给模型的 messages 数组
  id                INTEGER PRIMARY KEY,
  session_id        TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  seq               INTEGER NOT NULL,   -- 会话内的顺序，从 1 开始
  role              TEXT NOT NULL,      -- user | assistant | tool
  content           TEXT NOT NULL,      -- 正文。role=tool 时是工具输出
  reasoning_content TEXT,               -- 仅 assistant：推理模型的思考内容，后续请求原样回传
  tool_calls        TEXT,               -- 仅 assistant：请求调用的工具，JSON 数组
  tool_call_id      TEXT,               -- 仅 tool：回答的是哪个调用
  created_at        TEXT NOT NULL,
  UNIQUE (session_id, seq)
);

CREATE TABLE IF NOT EXISTS tool_calls (
  -- 工具执行记录，一次调用一行。args 和 output 在 messages 里也有，这里展开方便查询
  id          INTEGER PRIMARY KEY,
  session_id  TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  message_id  INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,  -- 发起调用的 assistant 消息
  trace_id    TEXT,                -- 所属任务，见 runs 表
  span_id     TEXT,                -- 这次调用的 tool span，见 spans 表
  call_id     TEXT NOT NULL,       -- 模型生成的调用 ID，只是工具调用的属性，不是 span ID
  name        TEXT NOT NULL,       -- read | write | edit | bash
  args        TEXT NOT NULL,       -- JSON
  output      TEXT NOT NULL,       -- 交给模型的结果
  is_error    INTEGER NOT NULL,    -- 1 表示工具失败或被拒绝。命令退出码非零不算
  duration_ms INTEGER,             -- 不含等待确认的时间。NULL 表示没有执行或没有记录
  created_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS runs (
  -- 一次任务（一次 Agent.Run）一行：从用户发出一条任务到 agent 停下。
  -- trace_id 就是任务 ID，也是 trace 的根。
  trace_id         TEXT PRIMARY KEY,  -- 32 位十六进制
  session_id       TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  user_seq         INTEGER NOT NULL DEFAULT 0,  -- 触发这条任务的用户消息，即 messages.seq
  created_at       TEXT NOT NULL,  -- 任务开始时间，UTC，下同
  finished_at      TEXT,           -- 任务结束时间；NULL 表示异常退出没来得及收尾
  stop_reason      TEXT NOT NULL DEFAULT '',  -- end_turn | max_tokens | max_turn_requests | cancelled | error
  wall_ms          INTEGER NOT NULL DEFAULT 0,  -- 任务总耗时
  context_build_ms INTEGER NOT NULL DEFAULT 0,  -- 加锁重读历史、拼 system/历史/tools 的耗时
  llm_ms           INTEGER NOT NULL DEFAULT 0,  -- 模型请求耗时之和，含失败的请求
  tool_ms          INTEGER NOT NULL DEFAULT 0,  -- 工具实际执行耗时之和，不含等待确认
  approval_ms      INTEGER NOT NULL DEFAULT 0   -- 等待用户确认的耗时之和
);

CREATE TABLE IF NOT EXISTS spans (
  -- 一次任务里的耗时单元，每个 span 一行。按 offset_ms 排序就是任务的时间线。
  -- 层级：run 根 span -> step（每一轮）-> context_build / llm / approval / tool。
  id             INTEGER PRIMARY KEY,
  span_id        TEXT NOT NULL UNIQUE,  -- 16 位十六进制
  trace_id       TEXT NOT NULL REFERENCES runs(trace_id) ON DELETE CASCADE,
  parent_span_id TEXT,                  -- 上层 span 的 span_id；NULL 表示根 span
  session_id     TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  kind           TEXT NOT NULL,   -- run | step | context_build | llm | approval | tool
  name           TEXT NOT NULL,   -- llm 是模型名，tool 和 approval 是工具名，其余同 kind
  started_at     TEXT NOT NULL,   -- 开始时间，UTC
  offset_ms      REAL NOT NULL,   -- 相对任务开始的毫秒数
  duration_ms    REAL NOT NULL,   -- 耗时，毫秒
  status         TEXT NOT NULL,   -- ok | error | cancelled
  created_at     TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS api_turns (
  -- 模型请求的统计，一次请求一行
  id                INTEGER PRIMARY KEY,
  session_id        TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  message_id        INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,  -- 这次请求得到的 assistant 消息
  trace_id          TEXT,                -- 所属任务，见 runs 表
  span_id           TEXT,                -- 这次请求的 llm span，见 spans 表
  prompt_tokens     INTEGER NOT NULL,  -- 输入，随历史变长而增长
  completion_tokens INTEGER NOT NULL,  -- 输出
  total_tokens      INTEGER NOT NULL,
  cache_hit_tokens  INTEGER NOT NULL DEFAULT 0,   -- 输入中命中缓存的部分
  cache_miss_tokens INTEGER NOT NULL DEFAULT 0,   -- 输入中未命中缓存的部分
  reasoning_tokens  INTEGER NOT NULL DEFAULT 0,   -- 输出中属于推理的部分，已包含在 completion_tokens 里
  credit            REAL NOT NULL DEFAULT 0,      -- 接口返回的 credit
  ttft_ms           INTEGER NOT NULL DEFAULT 0,   -- 首包耗时；0 表示没有测到
  latency_ms        INTEGER NOT NULL,
  finish_reason     TEXT NOT NULL,
  created_at        TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_tool_calls_session ON tool_calls(session_id);
CREATE INDEX IF NOT EXISTS idx_tool_calls_trace ON tool_calls(trace_id);
CREATE INDEX IF NOT EXISTS idx_api_turns_session ON api_turns(session_id);
CREATE INDEX IF NOT EXISTS idx_api_turns_trace ON api_turns(trace_id);
CREATE INDEX IF NOT EXISTS idx_runs_session ON runs(session_id);
CREATE INDEX IF NOT EXISTS idx_spans_trace ON spans(trace_id, offset_ms);
CREATE INDEX IF NOT EXISTS idx_spans_session ON spans(session_id);
CREATE INDEX IF NOT EXISTS idx_spans_parent ON spans(parent_span_id);
