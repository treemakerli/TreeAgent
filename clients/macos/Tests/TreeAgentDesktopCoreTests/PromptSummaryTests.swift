import Foundation
import ACPModel
@testable import TreeAgentDesktopCore

func testPromptSummary() {
    runTest("带缓存命中率") {
        let meta = Data(#"{"treeagent":{"steps":2,"toolCalls":1,"tokens":1937,"promptTokens":1500,"completionTokens":437,"cacheHitTokens":1024,"cacheMissTokens":476}}"#.utf8)
        Check.equal(
            PromptSummary.text(stopReason: .endTurn, metaJSON: meta),
            "完成 · 2 步 · 1 次工具 · 1937 tokens · 缓存命中 68%"
        )
    }

    runTest("首次请求命中率为 0") {
        let meta = Data(#"{"treeagent":{"steps":1,"toolCalls":0,"tokens":856,"promptTokens":855,"completionTokens":1,"cacheHitTokens":0,"cacheMissTokens":855}}"#.utf8)
        Check.equal(
            PromptSummary.text(stopReason: .endTurn, metaJSON: meta),
            "完成 · 1 步 · 0 次工具 · 856 tokens · 缓存命中 0%"
        )
    }

    runTest("旧版 TreeAgent 没有缓存字段") {
        let meta = Data(#"{"treeagent":{"steps":2,"toolCalls":1,"tokens":1937}}"#.utf8)
        Check.equal(
            PromptSummary.text(stopReason: .endTurn, metaJSON: meta),
            "完成 · 2 步 · 1 次工具 · 1937 tokens"
        )
    }

    runTest("没有统计或没有输入时只显示结束原因") {
        Check.equal(PromptSummary.text(stopReason: .endTurn, metaJSON: nil), "完成")
        let meta = Data(#"{"treeagent":{"steps":1,"tokens":10}}"#.utf8)
        Check.equal(PromptSummary.text(stopReason: .maxTokens, metaJSON: meta), "达到最大输出 token · 1 步 · 10 tokens")
        Check.equal(PromptSummary.text(stopReason: .cancelled, metaJSON: meta), "已中断 · 1 步 · 10 tokens")
    }
}
