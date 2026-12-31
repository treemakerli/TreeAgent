import Foundation
import ACPModel

// MARK: - 工具调用

public struct ToolItem: Identifiable {
    public let id: String
    public var title: String
    public var kind: ToolKind?
    public var status: ToolStatus
    public var content: [ToolCallContent]
    public var locations: [ToolLocation]
    public var rawInputJSON: String?

    public init(
        id: String,
        title: String = "",
        kind: ToolKind? = nil,
        status: ToolStatus = .pending,
        content: [ToolCallContent] = [],
        locations: [ToolLocation] = [],
        rawInputJSON: String? = nil
    ) {
        self.id = id
        self.title = title
        self.kind = kind
        self.status = status
        self.content = content
        self.locations = locations
        self.rawInputJSON = rawInputJSON
    }

    public init(call: ToolCallUpdate) {
        self.init(
            id: call.toolCallId,
            title: call.title ?? "",
            kind: call.kind,
            status: call.status ?? .pending,
            content: call.content,
            locations: call.locations ?? [],
            rawInputJSON: JSONDisplay.string(from: call.rawInput)
        )
    }

    /// tool_call_update 只带变化的字段；content 出现时整体替换（ACP 语义）。
    public mutating func merge(_ details: ToolCallUpdateDetails) {
        if let title = details.title, !title.isEmpty {
            self.title = title
        }
        if let kind = details.kind {
            self.kind = kind
        }
        if let status = details.status {
            self.status = status
        }
        if let content = details.content {
            self.content = content
        }
        if let locations = details.locations {
            self.locations = locations
        }
        if let rawInput = details.rawInput, let json = JSONDisplay.string(from: rawInput) {
            self.rawInputJSON = json
        }
    }
}

// MARK: - 对话流

public enum ChatItem: Identifiable {
    /// traceId 在实时任务里要等 `session/prompt` 回复才知道（之后回填），
    /// 历史重放里直接来自 `session/update` 的 `update._meta.treeagent.traceId`。
    case user(id: UUID, text: String, traceId: String?)
    case assistant(id: UUID, text: String)
    case tool(ToolItem)

    public var id: String {
        switch self {
        case .user(let id, _, _): return "user-\(id.uuidString)"
        case .assistant(let id, _): return "assistant-\(id.uuidString)"
        case .tool(let tool): return "tool-\(tool.id)"
        }
    }

    public var isUser: Bool {
        if case .user = self { return true }
        return false
    }

    /// 只有 user 消息记录所属任务的 traceId（一条 user 消息开启一轮）。
    public var traceId: String? {
        if case .user(_, _, let traceId) = self { return traceId }
        return nil
    }

    public var toolID: String? {
        if case .tool(let tool) = self { return tool.id }
        return nil
    }

    public var toolItem: ToolItem? {
        if case .tool(let tool) = self { return tool }
        return nil
    }
}

/// 把 ACP 的 session/update 归并成 UI 可以直接渲染的对话流。
public enum ChatReducer {
    /// traceId 非空表示这条 update 属于某个已知任务（历史重放时由 update._meta 带出），
    /// 记到该轮的 user 消息上；实时 update 不带 traceId，结束后再回填。
    public static func apply(_ update: SessionUpdate, traceId: String? = nil, to items: inout [ChatItem]) {
        switch update {
        case .userMessageChunk(let block):
            guard let text = block.plainText, !text.isEmpty else { return }
            if case .user(let id, let existing, let oldTrace)? = items.last {
                items[items.count - 1] = .user(id: id, text: existing + text, traceId: oldTrace ?? traceId)
            } else {
                items.append(.user(id: UUID(), text: text, traceId: traceId))
            }

        case .agentMessageChunk(let block):
            guard let text = block.plainText, !text.isEmpty else { return }
            if case .assistant(let id, let existing)? = items.last {
                items[items.count - 1] = .assistant(id: id, text: existing + text)
            } else {
                items.append(.assistant(id: UUID(), text: text))
            }

        case .toolCall(let call):
            let tool = ToolItem(call: call)
            if let index = items.firstIndex(where: { $0.toolID == tool.id }) {
                items[index] = .tool(tool)
            } else {
                items.append(.tool(tool))
            }

        case .toolCallUpdate(let details):
            if let index = items.firstIndex(where: { $0.toolID == details.toolCallId }) {
                if case .tool(var tool) = items[index] {
                    tool.merge(details)
                    items[index] = .tool(tool)
                }
            } else {
                var tool = ToolItem(id: details.toolCallId)
                tool.merge(details)
                items.append(.tool(tool))
            }

        default:
            // 目前 TreeAgent 只发上面几种；plan / 思考块等以后再加。
            break
        }
    }

    /// 实时任务结束时把 `session/prompt` 回复里的 traceId 回填到当前轮（最后一条 user 消息）。
    @discardableResult
    public static func attachTraceId(_ traceId: String, to items: inout [ChatItem]) -> Bool {
        guard let index = items.lastIndex(where: { $0.isUser }) else { return false }
        guard case .user(let id, let text, _) = items[index] else { return false }
        items[index] = .user(id: id, text: text, traceId: traceId)
        return true
    }
}

/// 对话流按轮切分：一条 user 消息开启一轮，到下一条 user 消息之前都属于这一轮
/// （中间可以有多步 assistant 文本和工具调用）。
public enum ChatRounds {
    /// 返回「轮末 item 下标 → traceId」；没有 traceId 的轮（旧会话 / 正在执行）不返回。
    public static func traceIdByRoundEnd(_ items: [ChatItem]) -> [Int: String] {
        var result: [Int: String] = [:]
        var roundTrace: String?
        for (index, item) in items.enumerated() {
            if item.isUser {
                roundTrace = item.traceId
            }
            let isRoundEnd = index == items.count - 1 || items[index + 1].isUser
            guard isRoundEnd else { continue }
            if let traceId = roundTrace {
                result[index] = traceId
            }
            roundTrace = nil
        }
        return result
    }
}

// MARK: - 展示辅助

public extension ContentBlock {
    var plainText: String? {
        if case .text(let content) = self {
            return content.text
        }
        return nil
    }
}

public extension String {
    /// 工具输出可能很长，先截断再交给界面，避免一次性渲染几万行。
    func clippedForDisplay(maxCharacters: Int = 6000) -> String {
        guard count > maxCharacters else { return self }
        let head = prefix(maxCharacters)
        return "\(head)\n…（输出过长，已截断，共 \(count) 字符）"
    }
}

public enum JSONDisplay {
    public static func string(from any: AnyCodable?) -> String? {
        guard let any else { return nil }
        return string(fromValue: any.value)
    }

    public static func string(fromValue value: Any) -> String? {
        if let string = value as? String {
            return string
        }
        guard JSONSerialization.isValidJSONObject(value),
              let data = try? JSONSerialization.data(
                withJSONObject: value,
                options: [.prettyPrinted, .sortedKeys, .withoutEscapingSlashes]
              ) else {
            return String(describing: value)
        }
        return String(data: data, encoding: .utf8)
    }
}

// MARK: - 权限确认

public enum PermissionChoice: Sendable {
    case allow
    case deny
    case cancel
}

/// 构造 TreeAgent 认得的权限回复：只有 outcome=selected 且 optionId=allow 才执行。
public enum PermissionOutcomeBuilder {
    public static func response(
        for choice: PermissionChoice,
        options: [PermissionOption]
    ) -> RequestPermissionResponse {
        switch choice {
        case .allow:
            if let option = options.first(where: { $0.optionId == "allow" })
                ?? options.first(where: { $0.kind.hasPrefix("allow") }) {
                return RequestPermissionResponse(outcome: PermissionOutcome(optionId: option.optionId))
            }
            return RequestPermissionResponse(outcome: PermissionOutcome(cancelled: true))
        case .deny:
            if let option = options.first(where: { $0.optionId == "reject" })
                ?? options.first(where: { $0.kind.hasPrefix("reject") }) {
                return RequestPermissionResponse(outcome: PermissionOutcome(optionId: option.optionId))
            }
            return RequestPermissionResponse(outcome: PermissionOutcome(cancelled: true))
        case .cancel:
            return RequestPermissionResponse(outcome: PermissionOutcome(cancelled: true))
        }
    }
}
