import SwiftUI
import ACPModel
import TreeAgentDesktopCore

struct ChatView: View {
    @ObservedObject var model: AgentModel

    var body: some View {
        VStack(spacing: 0) {
            ChatHeader(model: model)

            ScrollViewReader { proxy in
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 14) {
                        ForEach(model.items) { item in
                            ChatRow(item: item)
                        }
                        Color.clear.frame(height: 1).id("bottom")
                    }
                    .padding(.horizontal, 20)
                    .padding(.vertical, 16)
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
                .onChange(of: model.scrollTick) { _, _ in
                    withAnimation(.easeOut(duration: 0.15)) {
                        proxy.scrollTo("bottom", anchor: .bottom)
                    }
                }
            }

            if let permission = model.pendingPermission {
                PermissionCard(permission: permission) {
                    model.respondPermission(.allow)
                } onDeny: {
                    model.respondPermission(.deny)
                }
                .padding(.horizontal, 16)
                .padding(.bottom, 8)
            }

            Divider()
            ComposerView(model: model)
        }
    }
}

private struct ChatHeader: View {
    @ObservedObject var model: AgentModel

    var body: some View {
        HStack(alignment: .center, spacing: 10) {
            VStack(alignment: .leading, spacing: 2) {
                Text(model.currentTitle)
                    .font(.headline)
                    .lineLimit(1)
                Text((model.currentCWD as NSString).abbreviatingWithTildeInPath)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .truncationMode(.middle)
            }
            Spacer()
            if model.isRunning {
                ProgressView()
                    .controlSize(.small)
                Text("执行中…")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
            if let version = model.agentVersion {
                Text("treeagent \(version)")
                    .font(.caption2)
                    .foregroundStyle(.tertiary)
            }
        }
        .padding(.horizontal, 20)
        .padding(.vertical, 10)
        .background(.bar)
        Divider()
    }
}

private struct ChatRow: View {
    let item: ChatItem

    var body: some View {
        switch item {
        case .user(_, let text):
            UserBubble(text: text)
        case .assistant(_, let text):
            AssistantBubble(text: text)
        case .tool(let tool):
            ToolCallCard(tool: tool)
        }
    }
}

private struct UserBubble: View {
    let text: String

    var body: some View {
        VStack(alignment: .trailing, spacing: 4) {
            Text("你")
                .font(.caption2)
                .foregroundStyle(.secondary)
            Text(text)
                .textSelection(.enabled)
                .multilineTextAlignment(.leading)
                .padding(.horizontal, 12)
                .padding(.vertical, 8)
                .background(RoundedRectangle(cornerRadius: 10).fill(Color.accentColor.opacity(0.14)))
                .frame(maxWidth: 620, alignment: .trailing)
        }
        .frame(maxWidth: .infinity, alignment: .trailing)
    }
}

private struct AssistantBubble: View {
    let text: String

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            Label("TreeAgent", systemImage: "sparkle")
                .font(.caption)
                .foregroundStyle(.secondary)
            Text(text)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

private struct ComposerView: View {
    @ObservedObject var model: AgentModel

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(alignment: .bottom, spacing: 8) {
                ZStack(alignment: .topLeading) {
                    TextEditor(text: $model.inputText)
                        .font(.body)
                        .frame(minHeight: 58, maxHeight: 110)
                        .scrollContentBackground(.hidden)
                        .padding(6)
                        .background(RoundedRectangle(cornerRadius: 8).fill(Color(nsColor: .textBackgroundColor)))
                        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.secondary.opacity(0.25)))
                        .disabled(model.isRunning)

                    if model.inputText.isEmpty {
                        Text(model.isRunning ? "执行中…" : "输入任务，⌘↩ 发送")
                            .font(.body)
                            .foregroundStyle(.tertiary)
                            .padding(.top, 14)
                            .padding(.leading, 11)
                            .allowsHitTesting(false)
                    }
                }

                if model.isRunning {
                    Button("停止") {
                        model.cancel()
                    }
                    .keyboardShortcut(".", modifiers: .command)
                } else {
                    Button("发送") {
                        model.sendPrompt()
                    }
                    .buttonStyle(.borderedProminent)
                    .keyboardShortcut(.return, modifiers: .command)
                    .disabled(!model.canSend)
                }
            }

            Text(model.statusText ?? (model.isRunning ? "执行中…" : "⌘↩ 发送，⌘. 停止"))
                .font(.caption)
                .foregroundStyle(.secondary)
        }
        .padding(12)
    }
}
