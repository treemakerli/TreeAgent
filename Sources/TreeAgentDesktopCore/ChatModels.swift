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
    case user(id: UUID, text: String)
    case assistant(id: UUID, text: String)
    case tool(ToolItem)

    public var id: String {
        switch self {
        case .user(let id, _): return "user-\(id.uuidString)"
        case .assistant(let id, _): return "assistant-\(id.uuidString)"
        case .tool(let tool): return "tool-\(tool.id)"
        }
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
    public static func apply(_ update: SessionUpdate, to items: inout [ChatItem]) {
        switch update {
        case .userMessageChunk(let block):
            guard let text = block.plainText, !text.isEmpty else { return }
            if case .user(let id, let existing)? = items.last {
                items[items.count - 1] = .user(id: id, text: existing + text)
            } else {
                items.append(.user(id: UUID(), text: text))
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
