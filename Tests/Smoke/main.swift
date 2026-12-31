import Foundation
import ACPModel
import TreeAgentDesktopCore

// 冒烟脚本：对着真实的 treeagent 进程走一遍壳子的核心链路。
// 用法：SHELL=/bin/sh TREEAGENT_BIN=/path/to/treeagent swift run TreeAgentSmoke
// 可选：
//   TREEAGENT_SMOKE_SESSION=<sessionId>  重放指定历史会话（不调用模型）
//   TREEAGENT_SMOKE_PROMPT=1             真实发一条 prompt，自动同意一次 write 权限（会调用模型）

@MainActor
func printItems(_ items: [ChatItem], limit: Int = 8) {
    for item in items.prefix(limit) {
        switch item {
        case .user(_, let text, _):
            print("  user: \(text.prefix(50))")
        case .assistant(_, let text):
            print("  assistant: \(text.prefix(50))")
        case .tool(let tool):
            print("  tool: [\(tool.status.rawValue)] \(tool.title.prefix(50)) content=\(tool.content.count)")
        }
    }
}

/// 模拟点击「本轮统计」按钮，等 session/stats 返回。
@MainActor
func loadStats(_ model: AgentModel, traceId: String) async -> RunStats? {
    model.toggleStats(traceId: traceId)
    let deadline = Date().addingTimeInterval(10)
    while Date() < deadline {
        if case .loaded(let stats)? = model.statsState[traceId] {
            return stats
        }
        if case .failed(let message)? = model.statsState[traceId] {
            print("stats failed (\(traceId.prefix(8))): \(message)")
            return nil
        }
        try? await Task.sleep(nanoseconds: 50_000_000)
    }
    print("stats timeout (\(traceId.prefix(8)))")
    return nil
}

@MainActor
func runSmoke() async -> Int32 {
    let env = ProcessInfo.processInfo.environment
    let model = AgentModel()
    await model.start()

    guard model.phase == .ready else {
        print("SMOKE FAIL: 启动失败 phase=\(model.phase) error=\(model.errorMessage ?? "nil")")
        return 1
    }
    print("agent: \(model.agentPath ?? "?") v\(model.agentVersion ?? "?")")
    print("sessions: \(model.sessions.count)")

    let dir = FileManager.default.temporaryDirectory
        .appendingPathComponent("treeagent-smoke-\(UUID().uuidString)", isDirectory: true)
    try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    defer { try? FileManager.default.removeItem(at: dir) }

    await model.createSession(cwd: dir.path)
    guard let sessionID = model.currentSessionId else {
        print("SMOKE FAIL: 新建会话失败 error=\(model.errorMessage ?? "nil")")
        model.shutdown()
        return 1
    }
    print("new session: \(sessionID)")

    // 1. 重放一段历史会话，验证 session/update 的解码和渲染
    var target: SessionInfo?
    if let requested = env["TREEAGENT_SMOKE_SESSION"], !requested.isEmpty {
        target = model.sessions.first(where: { $0.sessionId.value == requested })
        if target == nil {
            print("SMOKE FAIL: 找不到会话 \(requested)")
            model.shutdown()
            return 1
        }
    } else {
        target = model.sessions.first(where: { $0.sessionId.value != sessionID && !($0.title ?? "").isEmpty })
    }

    if let existing = target {
        await model.openSession(existing)
        let deadline = Date().addingTimeInterval(5)
        while model.items.isEmpty && Date() < deadline {
            try? await Task.sleep(nanoseconds: 100_000_000)
        }
        print("replayed session \(existing.sessionId.value) (\(existing.title ?? "")): \(model.items.count) items")
        printItems(model.items, limit: 5)
        if model.items.isEmpty {
            print("SMOKE FAIL: loadSession 没有重放出任何对话项，error=\(model.errorMessage ?? "nil")")
            model.shutdown()
            return 1
        }
        let replayRounds = ChatRounds.traceIdByRoundEnd(model.items)
        print("replay rounds with traceId: \(replayRounds.count) (旧版 TreeAgent 写的会话可能没有)")
        if let replayTrace = replayRounds.max(by: { $0.key < $1.key })?.value {
            guard let stats = await loadStats(model, traceId: replayTrace) else {
                print("SMOKE FAIL: 重放轮次的 session/stats 查询失败")
                model.shutdown()
                return 1
            }
            print("replay stats: \(StatsText.overview(stats).joined(separator: " | "))")
            print("replay stats detail: rounds=\(stats.rounds.count) tools=\(stats.tools.count) spans=\(stats.spans.count)")
            guard stats.traceId == replayTrace, stats.steps == stats.rounds.count else {
                print("SMOKE FAIL: 重放轮次统计与 trace 对不上")
                model.shutdown()
                return 1
            }
        }
    } else {
        print("跳过历史重放：没有可用的历史会话")
    }

    // 2. 可选的真实 prompt：验证权限请求 -> 同意 -> 工具执行 -> 结束状态
    if env["TREEAGENT_SMOKE_PROMPT"] == "1" {
        let project = FileManager.default.homeDirectoryForCurrentUser
            .appendingPathComponent("GithubProjects/TreeAgent-Desktop/build/smoke-project", isDirectory: true)
        try? FileManager.default.createDirectory(at: project, withIntermediateDirectories: true)
        let filename = "smoke-\(UUID().uuidString.prefix(8)).txt"
        let targetPath = project.appendingPathComponent(filename).path

        await model.createSession(cwd: project.path)
        guard model.currentSessionId != nil else {
            print("SMOKE FAIL: prompt 会话创建失败 error=\(model.errorMessage ?? "nil")")
            model.shutdown()
            return 1
        }
        model.inputText = "请用 write 工具创建文件 \(filename)，内容只有一行：hello from smoke。完成后只回复“完成”，不要用其他工具。"
        model.sendPrompt()
        print("prompt sent, waiting (自动同意权限) …")

        let deadline = Date().addingTimeInterval(120)
        while model.isRunning && Date() < deadline {
            if let pending = model.pendingPermission {
                print("permission: \(pending.request.toolCall.title ?? "") -> allow")
                model.respondPermission(.allow)
            }
            try? await Task.sleep(nanoseconds: 100_000_000)
        }
        if model.isRunning {
            print("SMOKE FAIL: prompt 超时")
            model.cancel()
            try? await Task.sleep(nanoseconds: 500_000_000)
            model.shutdown()
            return 1
        }
        print("prompt stop: \(model.statusText ?? "nil")")
        printItems(model.items, limit: 20)
        if let error = model.errorMessage {
            print("prompt error: \(error)")
        }
        let promptRounds = ChatRounds.traceIdByRoundEnd(model.items)
        print("prompt rounds with traceId: \(promptRounds.count)")
        guard let promptTrace = promptRounds.max(by: { $0.key < $1.key })?.value else {
            print("SMOKE FAIL: prompt 结束后本轮没有 traceId")
            model.shutdown()
            return 1
        }
        guard let stats = await loadStats(model, traceId: promptTrace) else {
            print("SMOKE FAIL: 实时轮次的 session/stats 查询失败")
            model.shutdown()
            return 1
        }
        print("prompt stats: \(StatsText.overview(stats).joined(separator: " | "))")
        print("prompt stats detail: rounds=\(stats.rounds.count) tools=\(stats.tools.count) spans=\(stats.spans.count)")
        guard stats.traceId == promptTrace, stats.steps == stats.rounds.count, stats.wallMs > 0 else {
            print("SMOKE FAIL: 实时轮次统计与 trace 对不上")
            model.shutdown()
            return 1
        }
        // 再点一次收起
        model.toggleStats(traceId: promptTrace)
        print("stats collapsed: \(model.statsState[promptTrace] == nil)")
        let created = FileManager.default.fileExists(atPath: targetPath)
        print("file created: \(created) (\(filename))")
        if !created {
            print("SMOKE FAIL: 没有生成目标文件")
            model.shutdown()
            return 1
        }
    }

    model.shutdown()
    try? await Task.sleep(nanoseconds: 300_000_000)
    print("SMOKE OK")
    return 0
}

let exitCode = await runSmoke()
exit(exitCode)
