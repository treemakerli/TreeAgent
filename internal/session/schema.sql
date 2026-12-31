-- TreeAgent 持久化的全部内容。注释写在表内，sqlite3 里执行 .schema 也能看到。
--
-- 只有 sessions 和 messages 参与运行：恢复会话时读出来，拼成请求发给模型。
-- tool_calls 和 api_turns 只写不读，用来事后查看和统计，删掉也不影响继续对话。

CREATE TABLE IF NOT EXISTS sessions (
  -- 一次会话一行，创建后不再修改
  id            TEXT PRIMARY KEY,  -- 8 位十六进制，即 -s 参数的值
  title         TEXT NOT NULL,     -- 第一个任务的前 60 个字
  model         TEXT NOT NULL,     -- 恢复会话时沿用
  cwd           TEXT NOT NULL,     -- 工作目录，恢复会话时沿用
  system_prompt TEXT NOT NULL,     -- 每次请求都放在最前面，不在 messages 里重复
  created_at    TEXT NOT NULL      -- UTC 时间，下同
);

CREATE TABLE IF NOT EXISTS messages (
  -- 对话历史，一条消息一行。按 seq 读出来就是下次发给模型的 messages 数组
  id           INTEGER PRIMARY KEY,
  session_id   TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  seq          INTEGER NOT NULL,   -- 会话内的顺序，从 1 开始
  role         TEXT NOT NULL,      -- user | assistant | tool
  content      TEXT NOT NULL,      -- 正文。role=tool 时是工具输出
  tool_calls   TEXT,               -- 仅 assistant：请求调用的工具，JSON 数组
  tool_call_id TEXT,               -- 仅 tool：回答的是哪个调用
  created_at   TEXT NOT NULL,
  UNIQUE (session_id, seq)
);

CREATE TABLE IF NOT EXISTS tool_calls (
  -- 工具执行记录，一次调用一行。args 和 output 在 messages 里也有，这里展开方便查询
  id          INTEGER PRIMARY KEY,
  session_id  TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  message_id  INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,  -- 发起调用的 assistant 消息
  call_id     TEXT NOT NULL,       -- 模型生成的调用 ID
  name        TEXT NOT NULL,       -- read | write | edit | bash
  args        TEXT NOT NULL,       -- JSON
  output      TEXT NOT NULL,       -- 交给模型的结果
  is_error    INTEGER NOT NULL,    -- 1 表示工具失败或被拒绝。命令退出码非零不算
  duration_ms INTEGER,             -- 不含等待确认的时间。NULL 表示没有执行或没有记录
  created_at  TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS api_turns (
  -- 模型请求的统计，一次请求一行
  id                INTEGER PRIMARY KEY,
  session_id        TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  message_id        INTEGER NOT NULL REFERENCES messages(id) ON DELETE CASCADE,  -- 这次请求得到的 assistant 消息
  prompt_tokens     INTEGER NOT NULL,  -- 输入，随历史变长而增长
  completion_tokens INTEGER NOT NULL,  -- 输出
  total_tokens      INTEGER NOT NULL,
  cache_hit_tokens  INTEGER NOT NULL DEFAULT 0,   -- 输入中命中缓存的部分
  cache_miss_tokens INTEGER NOT NULL DEFAULT 0,   -- 输入中未命中缓存的部分
  latency_ms        INTEGER NOT NULL,
  finish_reason     TEXT NOT NULL,
  created_at        TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_tool_calls_session ON tool_calls(session_id);
CREATE INDEX IF NOT EXISTS idx_api_turns_session ON api_turns(session_id);
