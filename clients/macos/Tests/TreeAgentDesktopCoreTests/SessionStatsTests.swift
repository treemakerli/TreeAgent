import Foundation
import ACPModel
@testable import TreeAgentDesktopCore

private let sampleStatsJSON = """
{
  "traceId":"d096f21034fac06bb9be23aa4c48d0f2","sessionId":"72155b93","model":"deepseek-v4.1-flash",
  "startedAt":"2026-12-31T10:12:00.000Z","finishedAt":"2026-12-31T10:12:02.392Z","stopReason":"end_turn","status":"ok",
  "steps":2,"toolCalls":1,"tokens":2054,"promptTokens":1931,"completionTokens":123,
  "cacheHitTokens":1536,"cacheMissTokens":395,"reasoningTokens":0,"credit":0.02,
  "ttftMs":984,"throughput":293.6,"wallMs":2392,"contextBuildMs":1,"llmMs":2387,"toolMs":0,"approvalMs":0,"overheadMs":4,
  "rounds":[
    {"index":1,"spanId":"57a12f49","latencyMs":1379,"ttftMs":1283,"promptTokens":921,"completionTokens":20,"totalTokens":941,"cacheHitTokens":640,"cacheMissTokens":281,"reasoningTokens":0,"credit":0.01,"finishReason":"tool_calls"},
    {"index":2,"spanId":"e14c5f54","latencyMs":1009,"ttftMs":685,"promptTokens":1010,"completionTokens":103,"totalTokens":1113,"cacheHitTokens":896,"cacheMissTokens":114,"reasoningTokens":0,"credit":0.01,"finishReason":"stop"}
  ],
  "tools":[{"name":"read","calls":1,"errors":0,"totalMs":0.54,"avgMs":0.54,"maxMs":0.54}],
  "spans":[
    {"spanId":"66024158","parentSpanId":null,"kind":"run","name":"run","offsetMs":0,"durationMs":2392.65,"status":"ok"},
    {"spanId":"51cc8343","parentSpanId":"66024158","kind":"step","name":"step","offsetMs":1.82,"durationMs":1380.7,"status":"ok"},
    {"spanId":"51cc8344","parentSpanId":"51cc8343","kind":"tool","name":"read","offsetMs":2.5,"durationMs":0.5,"status":"ok"}
  ]
}
"""

private func sampleStats() throws -> RunStats {
    try JSONDecoder().decode(RunStats.self, from: Data(sampleStatsJSON.utf8))
}

func testReplayedUpdate() {
    runTest("update._meta 里的 traceId") {
        let json = #"{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"},"_meta":{"treeagent":{"traceId":"abc123"}}}}"#
        let decoded = try JSONDecoder().decode(ReplayedUpdate.self, from: Data(json.utf8))
        Check.equal(decoded.sessionId.value, "s1")
        Check.equal(decoded.traceId, "abc123")
        if case .agentMessageChunk(let block) = decoded.update {
            Check.equal(block.plainText, "hi")
        } else {
            Check.fail("应解码为 agent_message_chunk")
        }
    }

    runTest("没有 _meta 或没有 traceId 时为 nil") {
        let plain = #"{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}}"#
        Check.expect(try JSONDecoder().decode(ReplayedUpdate.self, from: Data(plain.utf8)).traceId == nil, "无 _meta 应为 nil")

        let otherMeta = #"{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"},"_meta":{"other":{"traceId":"x"}}}}"#
        Check.expect(try JSONDecoder().decode(ReplayedUpdate.self, from: Data(otherMeta.utf8)).traceId == nil, "别的扩展位应为 nil")

        let noTrace = #"{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"},"_meta":{"treeagent":{}}}}"#
        Check.expect(try JSONDecoder().decode(ReplayedUpdate.self, from: Data(noTrace.utf8)).traceId == nil, "treeagent 没有 traceId 应为 nil")
    }

    runTest("TraceMeta 从 JSON 和 _meta 字典取 traceId") {
        Check.equal(TraceMeta.traceId(fromJSON: Data(#"{"treeagent":{"traceId":"t1","steps":2}}"#.utf8)), "t1")
        Check.expect(TraceMeta.traceId(fromJSON: Data(#"{"treeagent":{"steps":2}}"#.utf8)) == nil, "没有 traceId 应为 nil")
        Check.expect(TraceMeta.traceId(fromJSON: nil) == nil, "nil 输入应为 nil")

        let meta = try JSONDecoder().decode(
            [String: AnyCodable].self,
            from: Data(#"{"treeagent":{"traceId":"t2","steps":3}}"#.utf8)
        )
        Check.equal(TraceMeta.traceId(in: meta), "t2")
    }
}

func testChatRounds() {
    runTest("重放 update 的 traceId 记到该轮 user 消息，按轮末下标索引") {
        var items: [ChatItem] = []
        func apply(_ json: String) throws {
            let decoded = try JSONDecoder().decode(ReplayedUpdate.self, from: Data(json.utf8))
            ChatReducer.apply(decoded.update, traceId: decoded.traceId, to: &items)
        }
        try apply(#"{"sessionId":"s1","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"第一轮"},"_meta":{"treeagent":{"traceId":"t1"}}}}"#)
        try apply(#"{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"看文件"},"_meta":{"treeagent":{"traceId":"t1"}}}}"#)
        try apply(#"{"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"c1","title":"read a","kind":"read","status":"completed","_meta":{"treeagent":{"traceId":"t1"}}}}"#)
        try apply(#"{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"完成"},"_meta":{"treeagent":{"traceId":"t1"}}}}"#)
        try apply(#"{"sessionId":"s1","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"第二轮"},"_meta":{"treeagent":{"traceId":"t2"}}}}"#)
        try apply(#"{"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"好的"},"_meta":{"treeagent":{"traceId":"t2"}}}}"#)

        Check.equal(items.count, 6)
        Check.equal(items[0].traceId, "t1")
        Check.equal(items[4].traceId, "t2")
        Check.expect(items[1].traceId == nil, "assistant 不重复存 traceId")
        Check.equal(ChatRounds.traceIdByRoundEnd(items), [3: "t1", 5: "t2"])
    }

    runTest("实时任务结束后回填 traceId") {
        var items: [ChatItem] = [
            .user(id: UUID(), text: "写文件", traceId: nil),
            .assistant(id: UUID(), text: "好的"),
            .tool(ToolItem(id: "c1", title: "write a.txt")),
        ]
        Check.expect(ChatRounds.traceIdByRoundEnd(items).isEmpty, "还没回填时没有按钮")
        Check.expect(ChatReducer.attachTraceId("live1", to: &items), "回填应成功")
        Check.equal(items[0].traceId, "live1")
        Check.equal(ChatRounds.traceIdByRoundEnd(items), [2: "live1"])
    }

    runTest("旧会话没有 traceId 不出按钮，也不会串到下一轮") {
        let items: [ChatItem] = [
            .user(id: UUID(), text: "旧问题", traceId: nil),
            .assistant(id: UUID(), text: "旧回答"),
            .user(id: UUID(), text: "旧问题2", traceId: nil),
            .assistant(id: UUID(), text: "旧回答2"),
        ]
        Check.expect(ChatRounds.traceIdByRoundEnd(items).isEmpty, "无 traceId 应为空")
        var empty: [ChatItem] = []
        Check.expect(!ChatReducer.attachTraceId("no-user", to: &empty), "没有 user 消息时回填失败")

        // 第一轮有 traceId、第二轮还没有（比如实时执行中）
        var mixed: [ChatItem] = [
            .user(id: UUID(), text: "第一轮", traceId: "t1"),
            .assistant(id: UUID(), text: "答"),
            .user(id: UUID(), text: "第二轮", traceId: nil),
            .assistant(id: UUID(), text: "执行中"),
        ]
        Check.equal(ChatRounds.traceIdByRoundEnd(mixed), [1: "t1"])
        mixed.append(.assistant(id: UUID(), text: "还在执行"))
        Check.equal(ChatRounds.traceIdByRoundEnd(mixed), [1: "t1"], "第二轮没有 traceId 不影响第一轮")
    }
}

func testSessionStatsDecoding() {
    runTest("RunStats 解码完整响应") {
        let stats = try sampleStats()
        Check.equal(stats.traceId, "d096f21034fac06bb9be23aa4c48d0f2")
        Check.equal(stats.sessionId, "72155b93")
        Check.equal(stats.model, "deepseek-v4.1-flash")
        Check.equal(stats.status, "ok")
        Check.equal(stats.stopReason, "end_turn")
        Check.equal(stats.steps, 2)
        Check.equal(stats.toolCalls, 1)
        Check.equal(stats.tokens, 2054)
        Check.equal(stats.promptTokens, 1931)
        Check.equal(stats.completionTokens, 123)
        Check.equal(stats.cacheHitTokens, 1536)
        Check.equal(stats.cacheMissTokens, 395)
        Check.equal(stats.credit, 0.02)
        Check.equal(stats.ttftMs, 984)
        Check.equal(stats.throughput, 293.6)
        Check.equal(stats.wallMs, 2392)
        Check.equal(stats.contextBuildMs, 1)
        Check.equal(stats.llmMs, 2387)
        Check.equal(stats.overheadMs, 4)
        Check.equal(stats.rounds.count, 2)
        Check.equal(stats.rounds[0].index, 1)
        Check.equal(stats.rounds[0].latencyMs, 1379)
        Check.equal(stats.rounds[0].finishReason, "tool_calls")
        Check.equal(stats.rounds[1].totalTokens, 1113)
        Check.equal(stats.tools.count, 1)
        Check.equal(stats.tools[0].name, "read")
        Check.equal(stats.tools[0].calls, 1)
        Check.equal(stats.tools[0].avgMs, 0.54)
        Check.equal(stats.spans.count, 3)
        Check.expect(stats.spans[0].parentSpanId == nil, "根 span 的 parentSpanId 应为 nil")
        Check.equal(stats.spans[1].parentSpanId, "66024158")
        Check.equal(stats.spans[2].kind, "tool")
        Check.equal(stats.spans[2].durationMs, 0.5)
    }

    runTest("StatsParams 编码为 sessionId/traceId") {
        let data = try JSONEncoder().encode(StatsParams(sessionId: "s1", traceId: "t1"))
        let obj = try JSONDecoder().decode([String: String].self, from: data)
        Check.equal(obj, ["sessionId": "s1", "traceId": "t1"])
    }
}

func testStatsText() {
    runTest("耗时格式") {
        Check.equal(StatsText.ms(945), "945 ms")
        Check.equal(StatsText.ms(0), "0 ms")
        Check.equal(StatsText.ms(1000), "1.00 s")
        Check.equal(StatsText.ms(2392), "2.39 s")
        Check.equal(StatsText.ms(0.54), "0.54 ms")
        Check.equal(StatsText.ms(2392.65), "2.39 s")
        Check.equal(StatsText.ms(0.0), "0.00 ms")
    }

    runTest("数字与缓存命中率") {
        Check.equal(StatsText.number(0.02, maxFractionDigits: 4), "0.02")
        Check.equal(StatsText.number(0.5, maxFractionDigits: 4), "0.5")
        Check.equal(StatsText.number(1.0), "1")
        Check.equal(StatsText.number(0), "0")
        Check.equal(StatsText.number(293.64, maxFractionDigits: 1), "293.6")
        Check.equal(StatsText.cacheHitPercent(hit: 1536, miss: 395), "80%")
        Check.equal(StatsText.cacheHitPercent(hit: 1024, miss: 476), "68%")
        Check.equal(StatsText.cacheHitPercent(hit: 100, miss: 0), "100%")
        Check.expect(StatsText.cacheHitPercent(hit: 0, miss: 0) == nil, "没有输入时不显示")
    }

    runTest("概览、请求、工具文案") {
        let stats = try sampleStats()
        let lines = StatsText.overview(stats)
        Check.equal(lines.count, 4)
        Check.equal(lines[0], "正常 · 完成 · deepseek-v4.1-flash")
        Check.equal(lines[1], "耗时 2.39 s（模型 2.39 s · 工具 0 ms · 确认 0 ms · 上下文 1 ms · 其他 4 ms）")
        Check.equal(lines[2], "2 步 · 1 次工具 · 2054 tokens（输入 1931 / 输出 123）")
        Check.equal(lines[3], "缓存命中 80%（1536/1931） · 首 token 984 ms · 吞吐 293.6 tok/s · credit 0.02")

        Check.equal(
            StatsText.roundSummary(stats.rounds[0]),
            "#1 · 耗时 1.38 s · 首 token 1283 ms · 921 → 20（941 tokens） · 缓存 69% · credit 0.01 · tool_calls"
        )
        Check.equal(
            StatsText.roundSummary(stats.rounds[1]),
            "#2 · 耗时 1.01 s · 首 token 685 ms · 1010 → 103（1113 tokens） · 缓存 89% · credit 0.01 · stop"
        )
        Check.equal(
            StatsText.toolSummary(stats.tools[0]),
            "read  1 次 · 合计 0.54 ms · 平均 0.54 ms · 最大 0.54 ms"
        )
        let failedTool = ToolStat(name: "bash", calls: 2, errors: 1, totalMs: 3.0, avgMs: 1.5, maxMs: 2.0)
        Check.equal(
            StatsText.toolSummary(failedTool),
            "bash  2 次（1 失败） · 合计 3.00 ms · 平均 1.50 ms · 最大 2.00 ms"
        )
        Check.equal(StatsText.spanDepths(stats.spans), [0, 1, 2])
    }

    runTest("状态映射") {
        Check.equal(StatsText.status("ok"), "正常")
        Check.equal(StatsText.status("error"), "失败")
        Check.equal(StatsText.status("cancelled"), "已中断")
        Check.equal(StatsText.status("weird"), "weird")
        Check.equal(StatsText.stopReason("end_turn"), "完成")
        Check.equal(StatsText.stopReason("cancelled"), "已中断")
        Check.equal(StatsText.stopReason("max_tokens"), "达到最大输出 token")
        Check.equal(StatsText.stopReason("weird"), "weird")
    }
}
