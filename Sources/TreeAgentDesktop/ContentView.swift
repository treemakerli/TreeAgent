import SwiftUI
import AppKit
import ACPModel
import TreeAgentDesktopCore

struct ContentView: View {
    @ObservedObject var model: AgentModel

    var body: some View {
        NavigationSplitView {
            SidebarView(model: model)
                .navigationSplitViewColumnWidth(min: 220, ideal: 260, max: 320)
        } detail: {
            detail
        }
        .task {
            await model.start()
        }
        .alert("出错了", isPresented: Binding(
            get: { model.errorMessage != nil },
            set: { if !$0 { model.errorMessage = nil } }
        )) {
            Button("好") { model.errorMessage = nil }
        } message: {
            Text(model.errorMessage ?? "")
        }
        .sheet(isPresented: $model.isSettingsPresented) {
            SettingsView(model: model)
        }
    }

    @ViewBuilder
    private var detail: some View {
        switch model.phase {
        case .idle, .starting:
            LaunchingView(path: model.agentPath)
        case .failed(let message):
            FailureView(message: message)
        case .ready:
            if model.currentSessionId == nil {
                WelcomeView(model: model)
            } else {
                ChatView(model: model)
            }
        }
    }
}

// MARK: - 侧边栏

private struct SidebarView: View {
    @ObservedObject var model: AgentModel

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 8) {
                Text("会话").font(.headline)
                Spacer()
                Button {
                    Task { await model.refreshSessions() }
                } label: {
                    Image(systemName: "arrow.clockwise")
                }
                .buttonStyle(.borderless)
                .help("刷新会话列表")
                .disabled(model.phase != .ready || model.isRunning)

                Button(action: chooseFolder) {
                    Image(systemName: "square.and.pencil")
                }
                .buttonStyle(.borderless)
                .help("选择项目目录，新建会话")
                .disabled(model.phase != .ready || model.isRunning)
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 10)

            Divider()

            List(selection: selection) {
                ForEach(model.sessions, id: \.sessionId.value) { session in
                    SessionRow(session: session)
                        .tag(session.sessionId.value)
                }
            }
            .listStyle(.sidebar)
            .disabled(model.isRunning)

            Divider()

            HStack(spacing: 8) {
                Button {
                    model.openSettings()
                } label: {
                    Label("设置", systemImage: "gearshape")
                        .font(.callout)
                }
                .buttonStyle(.borderless)
                .help("模型别名与 API 密钥")
                Spacer()
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 8)
        }
    }

    private var selection: Binding<String?> {
        Binding(
            get: { model.currentSessionId },
            set: { newValue in
                guard let newValue,
                      let session = model.sessions.first(where: { $0.sessionId.value == newValue }) else {
                    return
                }
                Task { await model.openSession(session) }
            }
        )
    }

    private func chooseFolder() {
        guard let path = pickProjectDirectory(defaultPath: model.preferredDirectoryPath) else { return }
        Task { await model.createSession(cwd: path) }
    }
}

private struct SessionRow: View {
    let session: SessionInfo

    var body: some View {
        VStack(alignment: .leading, spacing: 2) {
            Text(title)
                .font(.callout)
                .lineLimit(1)
            Text((session.cwd as NSString).abbreviatingWithTildeInPath)
                .font(.caption2)
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .truncationMode(.middle)
        }
        .padding(.vertical, 2)
    }

    private var title: String {
        if let title = session.title, !title.isEmpty {
            return title
        }
        return "未命名会话"
    }
}

// MARK: - 空状态 / 启动中 / 失败

private struct WelcomeView: View {
    @ObservedObject var model: AgentModel

    var body: some View {
        VStack(spacing: 14) {
            Image(systemName: "sparkles.rectangle.stack")
                .font(.system(size: 46))
                .foregroundStyle(.secondary)
            Text("TreeAgent")
                .font(.largeTitle.bold())
            Text("专门给 TreeAgent 做的图形壳子，只通过 ACP 协议和命令行 agent 通信。")
                .foregroundStyle(.secondary)
            Button("选择项目目录开始") {
                guard let path = pickProjectDirectory(defaultPath: model.preferredDirectoryPath) else { return }
                Task { await model.createSession(cwd: path) }
            }
            .buttonStyle(.borderedProminent)
            .controlSize(.large)

            if let path = model.agentPath {
                Text("agent：\(path)\(model.agentVersion.map { " · v\($0)" } ?? "")")
                    .font(.caption)
                    .foregroundStyle(.tertiary)
                    .textSelection(.enabled)
                    .padding(.top, 8)
            }
        }
        .padding(40)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

private struct LaunchingView: View {
    let path: String?

    var body: some View {
        VStack(spacing: 12) {
            ProgressView()
            Text("正在启动 TreeAgent…")
                .foregroundStyle(.secondary)
            if let path {
                Text(path)
                    .font(.caption)
                    .foregroundStyle(.tertiary)
                    .textSelection(.enabled)
            }
        }
        .padding(40)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

private struct FailureView: View {
    let message: String

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Label("TreeAgent 没有启动成功", systemImage: "exclamationmark.triangle.fill")
                .font(.title3.bold())
                .foregroundStyle(.orange)
            Text(message)
                .font(.callout)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
            Text("修好后重新打开 App 即可。")
                .font(.caption)
                .foregroundStyle(.secondary)
        }
        .padding(32)
        .frame(maxWidth: 640, alignment: .leading)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

// MARK: - 目录选择

@MainActor
func pickProjectDirectory(defaultPath: String) -> String? {
    let panel = NSOpenPanel()
    panel.title = "选择项目目录"
    panel.prompt = "开始会话"
    panel.canChooseDirectories = true
    panel.canChooseFiles = false
    panel.canCreateDirectories = true
    panel.allowsMultipleSelection = false
    panel.directoryURL = URL(fileURLWithPath: defaultPath)
    return panel.runModal() == .OK ? panel.url?.path : nil
}
