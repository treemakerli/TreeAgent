import Foundation
import Combine
import ACP
import ACPModel

/// 等待用户点“允许/拒绝”的一次权限确认。
public struct PendingPermission: Identifiable {
    public let id = UUID()
    public let request: RequestPermissionRequest

    public init(request: RequestPermissionRequest) {
        self.request = request
    }
}

/// 单轮统计（`session/stats`）的查询状态，按 traceId 索引。
public enum StatsState: Equatable {
    case loading
    case loaded(RunStats)
    case failed(String)
}

/// 壳子的状态机：持有 swift-acp 的 Client，把协议事件翻译成界面状态。
@MainActor
public final class AgentModel: ObservableObject {
    public enum Phase: Equatable {
        case idle
        case starting
        case ready
        case failed(String)
    }

    // MARK: 对外状态

    @Published public private(set) var phase: Phase = .idle
    @Published public private(set) var agentPath: String?
    @Published public private(set) var agentVersion: String?
    @Published public private(set) var sessions: [SessionInfo] = []
    @Published public private(set) var currentSessionId: String?
    @Published public private(set) var currentCWD: String = ""
    @Published public private(set) var items: [ChatItem] = []
    @Published public private(set) var isRunning = false
    @Published public private(set) var pendingPermission: PendingPermission?
    @Published public private(set) var statusText: String?
    @Published public private(set) var statsState: [String: StatsState] = [:]
    @Published public private(set) var scrollTick = 0
    @Published public var inputText: String = ""
    @Published public var errorMessage: String?

    // MARK: 内部

    private static let lastCWDKey = "TreeAgentDesktop.lastCWD"

    private let client = Client()
    private let delegate = AgentUIDelegate()
    private var eventsTask: Task<Void, Never>?
    private var permissionContinuation: CheckedContinuation<PermissionChoice, Never>?
    private var started = false
    private var shuttingDown = false

    public init() {}

    public var currentTitle: String {
        if let id = currentSessionId,
           let session = sessions.first(where: { $0.sessionId.value == id }),
           let title = session.title, !title.isEmpty {
            return title
        }
        return currentSessionId == nil ? "未选择会话" : "新会话"
    }

    public var canSend: Bool {
        !isRunning
            && currentSessionId != nil
            && !inputText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    public var preferredDirectoryPath: String {
        if !currentCWD.isEmpty {
            return currentCWD
        }
        if let last = UserDefaults.standard.string(forKey: Self.lastCWDKey),
           FileManager.default.fileExists(atPath: last) {
            return last
        }
        return FileManager.default.homeDirectoryForCurrentUser.path
    }

    // MARK: 启动 / 退出

    public func start() async {
        guard !started else { return }
        started = true

        guard let candidate = AgentLocator.locate() else {
            phase = .failed("""
            找不到 treeagent 可执行文件。
            调试时设置环境变量 TREEAGENT_BIN 指向本机编译产物；\
            发布包应内置 Contents/Resources/treeagent；\
            开发期默认查找 ~/GithubProjects/TreeAgent/treeagent。
            """)
            return
        }

        agentPath = candidate.url.path
        phase = .starting
        delegate.model = self
        await client.setDelegate(delegate)

        let client = self.client
        eventsTask = Task { [weak self] in
            let stream = await client.notifications
            for await notification in stream {
                guard let self, !Task.isCancelled else { break }
                self.receive(notification)
            }
            self?.handleEventStreamEnded()
        }

        do {
            try await client.launch(agentPath: candidate.url.path, arguments: ["acp"])
            let info = try await client.initialize(
                protocolVersion: 1,
                capabilities: ClientCapabilities(
                    fs: FileSystemCapabilities(readTextFile: false, writeTextFile: false),
                    terminal: false
                ),
                clientInfo: ClientInfo(
                    name: "TreeAgentDesktop",
                    title: "TreeAgent Desktop",
                    version: "0.1.0"
                ),
                timeout: 20
            )
            guard let agent = info.agentInfo, agent.name == "treeagent" else {
                let name = info.agentInfo?.name ?? "nil"
                phase = .failed("\(candidate.url.path) 不是 TreeAgent（agentInfo.name=\(name)）")
                return
            }
            agentVersion = agent.version
            phase = .ready
            await refreshSessions()
            // 调试 / 截图用：启动后直接打开指定会话
            if let requested = ProcessInfo.processInfo.environment["TREEAGENT_DESKTOP_OPEN_SESSION"],
               !requested.isEmpty,
               let session = sessions.first(where: { $0.sessionId.value == requested }) {
                await openSession(session)
            }
        } catch {
            phase = .failed("启动 TreeAgent 失败（\(candidate.url.path)，来源：\(candidate.source)）：\(Self.describe(error))")
        }
    }

    public func shutdown() {
        guard !shuttingDown else { return }
        shuttingDown = true
        eventsTask?.cancel()
        let client = self.client
        Task.detached { await client.terminate() }
    }

    private func handleEventStreamEnded() {
        guard !shuttingDown else { return }
        if phase == .ready {
            phase = .failed("treeagent 进程已退出")
        }
        if isRunning {
            isRunning = false
        }
        respondPermission(.cancel)
    }

    // MARK: 会话

    public func refreshSessions() async {
        do {
            let response = try await client.listSessions()
            sessions = response.sessions
        } catch {
            // 列表刷新失败不打断对话，只记录在错误提示里
            errorMessage = "刷新会话列表失败：\(Self.describe(error))"
        }
    }

    public func createSession(cwd: String) async {
        guard phase == .ready, !isRunning else { return }
        var isDirectory: ObjCBool = false
        guard FileManager.default.fileExists(atPath: cwd, isDirectory: &isDirectory), isDirectory.boolValue else {
            errorMessage = "目录不存在：\(cwd)"
            return
        }
        respondPermission(.cancel)
        do {
            let response = try await client.newSession(workingDirectory: cwd, mcpServers: [])
            currentSessionId = response.sessionId.value
            currentCWD = cwd
            items = []
            statusText = nil
            statsState = [:]
            pendingPermission = nil
            UserDefaults.standard.set(cwd, forKey: Self.lastCWDKey)
            scrollTick += 1
        } catch {
            errorMessage = "新建会话失败：\(Self.describe(error))"
        }
    }

    public func openSession(_ info: SessionInfo) async {
        guard phase == .ready, !isRunning else { return }
        if currentSessionId == info.sessionId.value { return }

        respondPermission(.cancel)
        currentSessionId = info.sessionId.value
        currentCWD = info.cwd
        items = []
        statusText = nil
        statsState = [:]
        pendingPermission = nil

        do {
            _ = try await client.loadSession(
                sessionId: info.sessionId,
                cwd: info.cwd,
                mcpServers: []
            )
            scrollTick += 1
        } catch {
            errorMessage = "打开会话失败：\(Self.describe(error))"
        }
    }

    // MARK: 对话

    public func sendPrompt() {
        let text = inputText.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty, !isRunning, let sessionId = currentSessionId, phase == .ready else { return }

        inputText = ""
        items.append(.user(id: UUID(), text: text, traceId: nil))
        isRunning = true
        statusText = nil
        scrollTick += 1

        let client = self.client
        Task { [weak self] in
            do {
                let response = try await client.sendPrompt(
                    sessionId: SessionId(sessionId),
                    content: [.text(TextContent(text: text))]
                )
                guard let self else { return }
                self.isRunning = false
                self.statusText = self.stopDescription(response)
                if let traceId = TraceMeta.traceId(in: response._meta) {
                    ChatReducer.attachTraceId(traceId, to: &self.items)
                }
                self.scrollTick += 1
                await self.refreshSessions()
            } catch {
                guard let self else { return }
                self.isRunning = false
                self.respondPermission(.cancel)
                self.errorMessage = "任务执行失败：\(Self.describe(error))"
            }
        }
    }

    public func cancel() {
        guard isRunning, let sessionId = currentSessionId else { return }
        respondPermission(.cancel)
        let client = self.client
        Task {
            try? await client.cancelSession(sessionId: SessionId(sessionId))
        }
    }

    // MARK: 单轮统计

    /// 点了统计按钮：还没查过就查一次并展开，已展开就收起。
    /// 查询失败后再点一次会重新查。
    public func toggleStats(traceId: String) {
        guard phase == .ready, let sessionId = currentSessionId else { return }
        if case .loading? = statsState[traceId] { return }
        if case .loaded? = statsState[traceId] {
            statsState.removeValue(forKey: traceId)
            return
        }
        statsState[traceId] = .loading

        let client = self.client
        Task { [weak self] in
            do {
                let response = try await client.sendRequest(
                    method: "session/stats",
                    params: StatsParams(sessionId: sessionId, traceId: traceId),
                    timeout: 10
                )
                guard let self, self.currentSessionId == sessionId else { return }
                if let error = response.error {
                    self.statsState[traceId] = .failed(error.message)
                    return
                }
                guard let result = response.result, !(result.value is NSNull) else {
                    self.statsState[traceId] = .failed("TreeAgent 没有返回统计结果")
                    return
                }
                let data = try JSONEncoder().encode(result)
                let stats = try JSONDecoder().decode(RunStats.self, from: data)
                self.statsState[traceId] = .loaded(stats)
            } catch {
                guard let self, self.currentSessionId == sessionId else { return }
                self.statsState[traceId] = .failed(Self.describe(error))
            }
        }
    }

    // MARK: 权限确认

    func askPermission(_ request: RequestPermissionRequest) async -> PermissionChoice {
        if permissionContinuation != nil {
            respondPermission(.deny)
        }
        return await withCheckedContinuation { continuation in
            permissionContinuation = continuation
            pendingPermission = PendingPermission(request: request)
        }
    }

    public func respondPermission(_ choice: PermissionChoice) {
        pendingPermission = nil
        guard let continuation = permissionContinuation else { return }
        permissionContinuation = nil
        continuation.resume(returning: choice)
    }

    // MARK: 协议事件

    private func receive(_ notification: JSONRPCNotification) {
        guard notification.method == "session/update", let params = notification.params else { return }
        guard let data = try? JSONEncoder().encode(params),
              let update = try? JSONDecoder().decode(ReplayedUpdate.self, from: data) else {
            return
        }
        guard update.sessionId.value == currentSessionId else { return }
        ChatReducer.apply(update.update, traceId: update.traceId, to: &items)
        scrollTick += 1
    }

    // MARK: 文案

    private func stopDescription(_ response: SessionPromptResponse) -> String {
        let metaJSON = response._meta.flatMap { try? JSONEncoder().encode($0) }
        return PromptSummary.text(stopReason: response.stopReason, metaJSON: metaJSON)
    }

    private static func describe(_ error: Error) -> String {
        if let clientError = error as? ClientError {
            return String(describing: clientError)
        }
        return error.localizedDescription
    }
}
