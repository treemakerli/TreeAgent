import Foundation
import ACPModel

// MARK: - traceId 提取

/// 从 `_meta` JSON（`session/prompt` 回复的 `_meta`、`session/update` 里 update 的 `_meta`）
/// 取出 `treeagent.traceId`。旧版 TreeAgent 没有这个字段时返回 nil。
public enum TraceMeta {
    public static func traceId(fromJSON data: Data?) -> String? {
        guard let data,
              let payload = try? JSONDecoder().decode(Payload.self, from: data) else {
            return nil
        }
        return payload.treeagent?.traceId
    }

    public static func traceId(in meta: [String: AnyCodable]?) -> String? {
        guard let meta, let data = try? JSONEncoder().encode(meta) else { return nil }
        return traceId(fromJSON: data)
    }

    private struct Payload: Decodable {
        let treeagent: Inner?
        struct Inner: Decodable {
            let traceId: String?
        }
    }
}

/// `session/update` 通知参数的自由解码结果。
/// swift-acp 的 `SessionUpdate` 只解 `sessionUpdate` 和 `content`，会丢掉 update 里的 `_meta`；
/// 历史重放时 traceId 就在 `update._meta.treeagent.traceId`，这里额外解出来。
struct ReplayedUpdate: Decodable {
    let sessionId: SessionId
    let update: SessionUpdate
    let traceId: String?

    private enum CodingKeys: String, CodingKey {
        case sessionId, update
    }

    private enum UpdateKeys: String, CodingKey {
        case meta = "_meta"
    }

    private struct MetaPayload: Decodable {
        let treeagent: Inner?
        struct Inner: Decodable {
            let traceId: String?
        }
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.container(keyedBy: CodingKeys.self)
        sessionId = try container.decode(SessionId.self, forKey: .sessionId)
        update = try container.decode(SessionUpdate.self, forKey: .update)
        var found: String?
        if let updateContainer = try? container.nestedContainer(keyedBy: UpdateKeys.self, forKey: .update),
           let meta = try? updateContainer.decode(MetaPayload.self, forKey: .meta) {
            found = meta.treeagent?.traceId
        }
        traceId = found
    }
}

// MARK: - session/stats

/// `session/stats` 请求参数。
struct StatsParams: Encodable {
    let sessionId: String
    let traceId: String
}

public struct RoundStat: Decodable, Equatable, Sendable {
    public let index: Int
    public let spanId: String
    public let latencyMs: Int
    public let ttftMs: Int
    public let promptTokens: Int
    public let completionTokens: Int
    public let totalTokens: Int
    public let cacheHitTokens: Int
    public let cacheMissTokens: Int
    public let reasoningTokens: Int
    public let credit: Double
    public let finishReason: String
}

public struct ToolStat: Decodable, Equatable, Sendable {
    public let name: String
    public let calls: Int
    public let errors: Int
    public let totalMs: Double
    public let avgMs: Double
    public let maxMs: Double
}

public struct SpanStat: Decodable, Equatable, Sendable {
    public let spanId: String
    public let parentSpanId: String?
    public let kind: String
    public let name: String
    public let offsetMs: Double
    public let durationMs: Double
    public let status: String
}

/// `session/stats` 的返回，字段与 TreeAgent docs/protocol.md「单轮统计」一致。
public struct RunStats: Decodable, Equatable, Sendable {
    public let traceId: String
    public let sessionId: String
    public let model: String
    public let startedAt: String
    public let finishedAt: String
    public let stopReason: String
    public let status: String

    public let steps: Int
    public let toolCalls: Int
    public let tokens: Int
    public let promptTokens: Int
    public let completionTokens: Int
    public let cacheHitTokens: Int
    public let cacheMissTokens: Int
    public let reasoningTokens: Int
    public let credit: Double
    public let ttftMs: Int
    public let throughput: Double
    public let wallMs: Int
    public let contextBuildMs: Int
    public let llmMs: Int
    public let toolMs: Int
    public let approvalMs: Int
    public let overheadMs: Int

    public let rounds: [RoundStat]
    public let tools: [ToolStat]
    public let spans: [SpanStat]
}

// MARK: - 展示文案

public enum StatsText {
    public static func status(_ raw: String) -> String {
        switch raw {
        case "ok": return "正常"
        case "error": return "失败"
        case "cancelled": return "已中断"
        default: return raw.isEmpty ? "未知" : raw
        }
    }

    public static func stopReason(_ raw: String) -> String {
        if let reason = StopReason(rawValue: raw) {
            return PromptSummary.stopText(reason)
        }
        return raw.isEmpty ? "未知" : raw
    }

    /// 整数毫秒：不到 1 秒显示 "945 ms"，否则 "2.39 s"。
    public static func ms(_ value: Int) -> String {
        guard value >= 1000 else { return "\(value) ms" }
        return String(format: "%.2f s", Double(value) / 1000)
    }

    /// 带小数的毫秒（工具耗时、span 耗时）："0.54 ms" / "2.39 s"。
    public static func ms(_ value: Double) -> String {
        guard value >= 1000 else { return String(format: "%.2f ms", value) }
        return String(format: "%.2f s", value / 1000)
    }

    /// 去掉小数末尾多余的 0："0.02"、"0.5"、"1"。
    public static func number(_ value: Double, maxFractionDigits: Int = 2) -> String {
        var text = String(format: "%.\(maxFractionDigits)f", value)
        while text.contains("."), text.hasSuffix("0") || text.hasSuffix(".") {
            text.removeLast()
        }
        return text.isEmpty ? "0" : text
    }

    public static func cacheHitPercent(hit: Int, miss: Int) -> String? {
        let total = hit + miss
        guard total > 0 else { return nil }
        let percent = Int((Double(hit) * 100 / Double(total)).rounded())
        return "\(percent)%"
    }

    /// 统计面板顶部的概览行。
    public static func overview(_ s: RunStats) -> [String] {
        var lines: [String] = []
        lines.append("\(status(s.status)) · \(stopReason(s.stopReason)) · \(s.model.isEmpty ? "未知模型" : s.model)")
        lines.append("耗时 \(ms(s.wallMs))（模型 \(ms(s.llmMs)) · 工具 \(ms(s.toolMs)) · 确认 \(ms(s.approvalMs)) · 上下文 \(ms(s.contextBuildMs)) · 其他 \(ms(s.overheadMs))）")
        var tokensLine = "\(s.steps) 步 · \(s.toolCalls) 次工具 · \(s.tokens) tokens（输入 \(s.promptTokens) / 输出 \(s.completionTokens)"
        if s.reasoningTokens > 0 {
            tokensLine += "，其中推理 \(s.reasoningTokens)"
        }
        tokensLine += "）"
        lines.append(tokensLine)
        var extras: [String] = []
        if let percent = cacheHitPercent(hit: s.cacheHitTokens, miss: s.cacheMissTokens) {
            extras.append("缓存命中 \(percent)（\(s.cacheHitTokens)/\(s.cacheHitTokens + s.cacheMissTokens)）")
        }
        if s.ttftMs > 0 {
            extras.append("首 token \(s.ttftMs) ms")
        }
        if s.throughput > 0 {
            extras.append("吞吐 \(number(s.throughput, maxFractionDigits: 1)) tok/s")
        }
        if s.credit != 0 {
            extras.append("credit \(number(s.credit, maxFractionDigits: 4))")
        }
        if !extras.isEmpty {
            lines.append(extras.joined(separator: " · "))
        }
        return lines
    }

    public static func roundSummary(_ r: RoundStat) -> String {
        var parts = ["#\(r.index)", "耗时 \(ms(r.latencyMs))"]
        if r.ttftMs > 0 {
            parts.append("首 token \(r.ttftMs) ms")
        }
        parts.append("\(r.promptTokens) → \(r.completionTokens)（\(r.totalTokens) tokens）")
        if let percent = cacheHitPercent(hit: r.cacheHitTokens, miss: r.cacheMissTokens) {
            parts.append("缓存 \(percent)")
        }
        if r.credit != 0 {
            parts.append("credit \(number(r.credit, maxFractionDigits: 4))")
        }
        if !r.finishReason.isEmpty {
            parts.append(r.finishReason)
        }
        return parts.joined(separator: " · ")
    }

    public static func toolSummary(_ t: ToolStat) -> String {
        let errors = t.errors > 0 ? "（\(t.errors) 失败）" : ""
        return "\(t.name)  \(t.calls) 次\(errors) · 合计 \(ms(t.totalMs)) · 平均 \(ms(t.avgMs)) · 最大 \(ms(t.maxMs))"
    }

    /// 按 parentSpanId 给时间线算缩进层级；spans 按 offsetMs 升序，父 span 通常在子 span 前面。
    public static func spanDepths(_ spans: [SpanStat]) -> [Int] {
        var depthByID: [String: Int] = [:]
        var result: [Int] = []
        for span in spans {
            let depth: Int
            if let parent = span.parentSpanId, let parentDepth = depthByID[parent] {
                depth = parentDepth + 1
            } else {
                depth = 0
            }
            depthByID[span.spanId] = depth
            result.append(depth)
        }
        return result
    }
}
