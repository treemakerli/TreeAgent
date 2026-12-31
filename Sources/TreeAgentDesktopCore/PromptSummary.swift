import Foundation
import ACPModel

/// 任务结束后状态栏上的一行统计，数据来自 `session/prompt` 回复的 `_meta.treeagent`。
public enum PromptSummary {
    private struct TurnStats: Decodable {
        let steps: Int?
        let toolCalls: Int?
        let tokens: Int?
        let promptTokens: Int?
        let completionTokens: Int?
        let cacheHitTokens: Int?
        let cacheMissTokens: Int?
    }

    private struct PromptMeta: Decodable {
        let treeagent: TurnStats?
    }

    /// metaJSON 是 `response._meta` 编码后的 JSON，没有时传 nil。
    /// 旧版 TreeAgent 没有缓存字段，这时只显示步数、工具次数和 token 总数。
    public static func text(stopReason: StopReason, metaJSON: Data?) -> String {
        let base = stopText(stopReason)
        guard let metaJSON,
              let decoded = try? JSONDecoder().decode(PromptMeta.self, from: metaJSON),
              let stats = decoded.treeagent else {
            return base
        }
        var parts = [base]
        if let steps = stats.steps { parts.append("\(steps) 步") }
        if let tools = stats.toolCalls { parts.append("\(tools) 次工具") }
        if let tokens = stats.tokens { parts.append("\(tokens) tokens") }
        if let hit = stats.cacheHitTokens, let miss = stats.cacheMissTokens, hit + miss > 0 {
            let percent = Int((Double(hit) * 100 / Double(hit + miss)).rounded())
            parts.append("缓存命中 \(percent)%")
        }
        return parts.joined(separator: " · ")
    }

    private static func stopText(_ stopReason: StopReason) -> String {
        switch stopReason {
        case .endTurn: return "完成"
        case .maxTokens: return "达到最大输出 token"
        case .maxTurnRequests: return "达到最大轮次"
        case .cancelled: return "已中断"
        case .refusal: return "模型拒绝回答"
        }
    }
}
