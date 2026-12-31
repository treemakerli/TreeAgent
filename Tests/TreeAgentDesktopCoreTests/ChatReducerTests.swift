import Foundation
import ACPModel
@testable import TreeAgentDesktopCore

private func decodeUpdate(_ json: String) throws -> SessionUpdate {
    let data = Data(json.utf8)
    let notification = try JSONDecoder().decode(SessionUpdateNotification.self, from: data)
    return notification.update
}

func testChatReducer() {
    runTest("用户和助手分片合并") {
        var items: [ChatItem] = []
        ChatReducer.apply(try decodeUpdate("""
        {"sessionId":"s1","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"帮我"}}}
        """), to: &items)
        ChatReducer.apply(try decodeUpdate("""
        {"sessionId":"s1","update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"看看代码"}}}
        """), to: &items)
        ChatReducer.apply(try decodeUpdate("""
        {"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"好的，"}}}
        """), to: &items)
        ChatReducer.apply(try decodeUpdate("""
        {"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"我先读一下文件。"}}}
        """), to: &items)

        Check.equal(items.count, 2)
        if case .user(_, let userText, _) = items[0] {
            Check.equal(userText, "帮我看看代码")
        } else {
            Check.fail("第一条应为用户消息")
        }
        if case .assistant(_, let assistantText) = items[1] {
            Check.equal(assistantText, "好的，我先读一下文件。")
        } else {
            Check.fail("第二条应为助手消息")
        }
    }

    runTest("tool_call 带 diff，完成后保留 diff") {
        var items: [ChatItem] = []

        // TreeAgent 真实的 edit tool_call 形状
        ChatReducer.apply(try decodeUpdate("""
        {"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"call_1","title":"edit main.go","name":"edit","kind":"edit","status":"in_progress","content":[{"type":"diff","path":"/tmp/main.go","oldText":"old\\n","newText":"new\\n"}],"locations":[{"path":"/tmp/main.go"}],"rawInput":{"path":"main.go"}}}
        """), to: &items)

        Check.equal(items.count, 1)
        guard let tool = items[0].toolItem else {
            Check.fail("应为工具项")
            return
        }
        Check.equal(tool.id, "call_1")
        Check.equal(tool.title, "edit main.go")
        Check.equal(tool.kind, .edit)
        Check.equal(tool.status, .inProgress)
        Check.equal(tool.locations.first?.path, "/tmp/main.go")
        Check.expect(tool.rawInputJSON?.contains("main.go") == true, "rawInput 应保留")

        if case .diff(let diff)? = tool.content.first {
            Check.equal(diff.oldText, "old\n")
            Check.equal(diff.newText, "new\n")
        } else {
            Check.fail("应带 diff 内容")
        }

        // 成功完成时 TreeAgent 不带 content，diff 必须保留
        ChatReducer.apply(try decodeUpdate("""
        {"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"call_1","status":"completed"}}
        """), to: &items)

        guard let updated = items[0].toolItem else {
            Check.fail("应为工具项")
            return
        }
        Check.equal(updated.status, .completed)
        Check.equal(updated.content.count, 1)
        if case .diff? = updated.content.first {} else {
            Check.fail("完成后应保留 diff")
        }
    }

    runTest("失败的 tool_call_update 替换成文本输出") {
        var items: [ChatItem] = []

        ChatReducer.apply(try decodeUpdate("""
        {"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"call_2","title":"bash","kind":"execute","status":"pending"}}
        """), to: &items)
        ChatReducer.apply(try decodeUpdate("""
        {"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"call_2","status":"failed","content":[{"type":"content","content":{"type":"text","text":"ERROR: exit status 1"}}]}}
        """), to: &items)

        guard let tool = items[0].toolItem else {
            Check.fail("应为工具项")
            return
        }
        Check.equal(tool.status, .failed)
        Check.equal(tool.content.count, 1)
        if case .content(let block)? = tool.content.first, let text = block.plainText {
            Check.equal(text, "ERROR: exit status 1")
        } else {
            Check.fail("失败时应带文本输出")
        }
    }

    runTest("没有前置 tool_call 的更新会补建条目") {
        var items: [ChatItem] = []
        ChatReducer.apply(try decodeUpdate("""
        {"sessionId":"s1","update":{"sessionUpdate":"tool_call_update","toolCallId":"call_3","status":"completed","content":[{"type":"content","content":{"type":"text","text":"ok"}}]}}
        """), to: &items)

        Check.equal(items.count, 1)
        Check.equal(items[0].toolItem?.status, .completed)
        Check.equal(items[0].toolItem?.title, "")
    }

    runTest("助手文本与工具交错") {
        var items: [ChatItem] = []
        ChatReducer.apply(try decodeUpdate("""
        {"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"先看看"}}}
        """), to: &items)
        ChatReducer.apply(try decodeUpdate("""
        {"sessionId":"s1","update":{"sessionUpdate":"tool_call","toolCallId":"c1","title":"read a.go","kind":"read","status":"in_progress"}}
        """), to: &items)
        ChatReducer.apply(try decodeUpdate("""
        {"sessionId":"s1","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"看完了"}}}
        """), to: &items)

        Check.equal(items.count, 3)
        if case .assistant(_, let first) = items[0] {
            Check.equal(first, "先看看")
        } else {
            Check.fail("第一条应为助手消息")
        }
        Check.expect(items[1].toolItem != nil, "第二条应为工具项")
        if case .assistant(_, let second) = items[2] {
            Check.equal(second, "看完了")
        } else {
            Check.fail("第三条应为助手消息")
        }
    }
}

func testPermissionOutcome() {
    runTest("TreeAgent 的 allow/reject 选项映射") {
        let options = [
            PermissionOption(kind: "allow_once", name: "允许", optionId: "allow"),
            PermissionOption(kind: "reject_once", name: "拒绝", optionId: "reject"),
        ]
        let allowed = PermissionOutcomeBuilder.response(for: .allow, options: options)
        Check.equal(allowed.outcome.outcome, "selected")
        Check.equal(allowed.outcome.optionId, "allow")

        let rejected = PermissionOutcomeBuilder.response(for: .deny, options: options)
        Check.equal(rejected.outcome.outcome, "selected")
        Check.equal(rejected.outcome.optionId, "reject")

        let cancelled = PermissionOutcomeBuilder.response(for: .cancel, options: options)
        Check.equal(cancelled.outcome.outcome, "cancelled")
        Check.expect(cancelled.outcome.optionId == nil, "cancelled 不应带 optionId")
    }

    runTest("没有可选项时 allow 降级为 cancelled") {
        let response = PermissionOutcomeBuilder.response(for: .allow, options: [])
        Check.equal(response.outcome.outcome, "cancelled")
    }
}

func testDisplayHelpers() {
    runTest("长文本截断") {
        let short = "abc"
        Check.equal(short.clippedForDisplay(maxCharacters: 10), "abc")
        let long = String(repeating: "x", count: 20)
        let clipped = long.clippedForDisplay(maxCharacters: 10)
        Check.expect(clipped.hasPrefix("xxxxxxxxxx\n"), "应保留前 10 个字符")
        Check.expect(clipped.contains("共 20 字符"), "应说明总长度")
    }
}
