import SwiftUI
import AppKit
import ACPModel
import TreeAgentDesktopCore

extension ToolStatus {
    var label: String {
        switch self {
        case .pending: return "等待确认"
        case .inProgress: return "执行中"
        case .completed: return "完成"
        case .failed: return "失败"
        }
    }

    var symbolName: String {
        switch self {
        case .pending: return "hourglass"
        case .inProgress: return "arrow.triangle.2.circlepath"
        case .completed: return "checkmark.circle.fill"
        case .failed: return "xmark.octagon.fill"
        }
    }

    var tint: Color {
        switch self {
        case .pending: return .orange
        case .inProgress: return .blue
        case .completed: return .green
        case .failed: return .red
        }
    }
}

struct ToolCallCard: View {
    let tool: ToolItem
    @State private var userExpanded: Bool?

    private var expanded: Bool {
        userExpanded ?? defaultExpanded
    }

    /// 内容比较长（比如 read 读了一整个文件）时默认折叠，用户点开再看。
    private var defaultExpanded: Bool {
        Self.contentLength(of: tool) <= 1200
    }

    private static func contentLength(of tool: ToolItem) -> Int {
        tool.content.reduce(0) { partial, entry in
            switch entry {
            case .content(let block):
                return partial + (block.plainText?.count ?? 0)
            case .diff(let diff):
                return partial + (diff.oldText?.count ?? 0) + diff.newText.count
            case .terminal:
                return partial
            }
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            Button {
                userExpanded = !expanded
            } label: {
                HStack(spacing: 8) {
                    Image(systemName: tool.status.symbolName)
                        .foregroundStyle(tool.status.tint)
                    Image(systemName: (tool.kind ?? .other).symbolName)
                        .foregroundStyle(.secondary)
                    Text(tool.title.isEmpty ? "工具调用" : tool.title)
                        .font(.callout)
                        .fontWeight(.medium)
                        .lineLimit(2)
                        .multilineTextAlignment(.leading)
                    Spacer(minLength: 8)
                    Text(tool.status.label)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                    Image(systemName: expanded ? "chevron.down" : "chevron.right")
                        .font(.caption2)
                        .foregroundStyle(.tertiary)
                }
            }
            .buttonStyle(.plain)

            if expanded {
                ToolContentView(content: tool.content, rawInputJSON: tool.rawInputJSON)
            }
        }
        .padding(10)
        .frame(maxWidth: 760, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 10).fill(Color(nsColor: .controlBackgroundColor)))
        .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.secondary.opacity(0.18)))
    }
}

struct ToolContentView: View {
    let content: [ToolCallContent]
    let rawInputJSON: String?

    var body: some View {
        if content.isEmpty {
            if let raw = rawInputJSON, !raw.isEmpty {
                Text(raw.clippedForDisplay(maxCharacters: 2000))
                    .font(.system(.caption, design: .monospaced))
                    .textSelection(.enabled)
                    .foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        } else {
            VStack(alignment: .leading, spacing: 8) {
                ForEach(Array(content.enumerated()), id: \.offset) { _, entry in
                    switch entry {
                    case .content(let block):
                        if let text = block.plainText, !text.isEmpty {
                            Text(text.clippedForDisplay())
                                .font(.system(.caption, design: .monospaced))
                                .textSelection(.enabled)
                                .frame(maxWidth: .infinity, alignment: .leading)
                        }
                    case .diff(let diff):
                        DiffView(path: diff.path, oldText: diff.oldText, newText: diff.newText)
                    case .terminal(let terminal):
                        Text("终端：\(terminal.terminalId)")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                    }
                }
            }
        }
    }
}

struct DiffView: View {
    let path: String
    let oldText: String?
    let newText: String

    var body: some View {
        let lines = LineDiff.diff(old: oldText, new: newText)
        VStack(alignment: .leading, spacing: 4) {
            Text((path as NSString).abbreviatingWithTildeInPath)
                .font(.caption2)
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .truncationMode(.middle)
            ScrollView(.horizontal, showsIndicators: true) {
                VStack(alignment: .leading, spacing: 0) {
                    ForEach(Array(lines.enumerated()), id: \.offset) { _, line in
                        Text(line.prefix + line.text)
                            .font(.system(.caption, design: .monospaced))
                            .textSelection(.enabled)
                            .padding(.horizontal, 6)
                            .padding(.vertical, 1)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .background(backgroundColor(for: line.kind))
                    }
                }
                .padding(.vertical, 4)
            }
            .background(Color(nsColor: .textBackgroundColor))
            .clipShape(RoundedRectangle(cornerRadius: 6))
            .overlay(RoundedRectangle(cornerRadius: 6).stroke(Color.secondary.opacity(0.15)))
        }
    }

    private func backgroundColor(for kind: DiffLineKind) -> Color {
        switch kind {
        case .added: return Color.green.opacity(0.16)
        case .removed: return Color.red.opacity(0.16)
        case .context: return .clear
        }
    }
}

struct PermissionCard: View {
    let permission: PendingPermission
    let onAllow: () -> Void
    let onDeny: () -> Void

    var body: some View {
        let toolCall = permission.request.toolCall
        VStack(alignment: .leading, spacing: 10) {
            HStack(spacing: 6) {
                Image(systemName: "shield.lefthalf.filled")
                    .foregroundStyle(.orange)
                Text("需要你的确认")
                    .font(.headline)
                Spacer()
                if let kind = toolCall.kind {
                    Text(kind.rawValue)
                        .font(.caption2)
                        .foregroundStyle(.tertiary)
                }
            }

            Text(toolCall.title ?? "工具调用")
                .font(.callout)
                .fontWeight(.medium)
                .textSelection(.enabled)

            ToolContentView(
                content: toolCall.content,
                rawInputJSON: JSONDisplay.string(from: toolCall.rawInput)
            )

            HStack {
                Spacer()
                Button("拒绝", role: .destructive, action: onDeny)
                    .keyboardShortcut(.escape, modifiers: [])
                Button("允许", action: onAllow)
                    .buttonStyle(.borderedProminent)
                    .keyboardShortcut(.return, modifiers: .command)
            }
        }
        .padding(12)
        .background(RoundedRectangle(cornerRadius: 12).fill(Color(nsColor: .controlBackgroundColor)))
        .overlay(RoundedRectangle(cornerRadius: 12).stroke(Color.orange.opacity(0.5)))
    }
}
