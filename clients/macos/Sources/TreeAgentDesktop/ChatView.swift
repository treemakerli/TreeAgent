import SwiftUI
import ACPModel
import TreeAgentDesktopCore

struct ChatView: View {
    @ObservedObject var model: AgentModel

    /// 轮末 item 下标 → 该轮 traceId（旧会话没有 traceId，不出按钮）。
    private var roundEnds: [Int: String] {
        ChatRounds.traceIdByRoundEnd(model.items)
    }

    var body: some View {
        let roundEnds = self.roundEnds
        VStack(spacing: 0) {
            ChatHeader(model: model)

            ScrollViewReader { proxy in
                ScrollView {
                    LazyVStack(alignment: .leading, spacing: 14) {
                        ForEach(Array(model.items.enumerated()), id: \.element.id) { index, item in
                            VStack(alignment: .leading, spacing: 8) {
                                ChatRow(item: item)
                                if let traceId = roundEnds[index] {
                                    RoundStatsSection(model: model, traceId: traceId)
                                }
                            }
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
            modelMenu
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

    /// 模型下拉：选项来自会话的 ACP configOptions，切换走 session/set_config_option。
    @ViewBuilder
    private var modelMenu: some View {
        if let label = model.currentModelLabel, !model.modelChoices.isEmpty {
            Menu {
                ForEach(model.modelChoices, id: \.value.value) { choice in
                    Button {
                        model.setModel(choice.value.value)
                    } label: {
                        if choice.value.value == model.currentModelValue {
                            Label(choice.name, systemImage: "checkmark")
                        } else {
                            Text(choice.name)
                        }
                    }
                }
            } label: {
                HStack(spacing: 4) {
                    Image(systemName: "cpu")
                    Text(SessionConfigOptions.shortLabel(label))
                        .lineLimit(1)
                    if model.isSwitchingModel {
                        ProgressView()
                            .controlSize(.mini)
                    }
                }
                .font(.caption)
                .padding(.horizontal, 8)
                .padding(.vertical, 3)
                .background(Capsule().fill(Color.secondary.opacity(0.1)))
                .overlay(Capsule().stroke(Color.secondary.opacity(0.25)))
            }
            .menuStyle(.borderlessButton)
            .fixedSize()
            .disabled(model.isRunning || model.isSwitchingModel)
            .help(label)
        }
    }
}

private struct ChatRow: View {
    let item: ChatItem

    var body: some View {
        switch item {
        case .user(_, let text, _):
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
