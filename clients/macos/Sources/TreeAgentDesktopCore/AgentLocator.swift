import Foundation

/// treeagent 可执行文件的位置和来源。
public struct AgentCandidate: Equatable, Sendable {
    public let url: URL
    public let source: String

    public init(url: URL, source: String) {
        self.url = url
        self.source = source
    }
}

/// 按优先级查找 treeagent：
/// 1. 环境变量 TREEAGENT_BIN（调试时指向本机最新编译产物）
/// 2. App 包内置的 Contents/Resources/treeagent（发布包走这条）
/// 3. 开发期 fallback：~/GithubProjects/TreeAgent/treeagent（仓库根目录 go build 的产物）
public enum AgentLocator {
    public static let envKey = "TREEAGENT_BIN"
    public static let bundledExecutableName = "treeagent"
    public static let devFallbackRelativePath = "GithubProjects/TreeAgent/treeagent"

    public static func locate(
        environment: [String: String] = ProcessInfo.processInfo.environment,
        bundleResourceURL: URL? = Bundle.main.resourceURL,
        homeDirectory: URL = FileManager.default.homeDirectoryForCurrentUser,
        isExecutable: (URL) -> Bool = { FileManager.default.isExecutableFile(atPath: $0.path) }
    ) -> AgentCandidate? {
        var candidates: [AgentCandidate] = []

        if let override = environment[envKey], !override.isEmpty {
            candidates.append(AgentCandidate(
                url: URL(fileURLWithPath: (override as NSString).expandingTildeInPath),
                source: "环境变量 \(envKey)"
            ))
        }
        if let resources = bundleResourceURL {
            candidates.append(AgentCandidate(
                url: resources.appendingPathComponent(bundledExecutableName),
                source: "App 内置"
            ))
        }
        candidates.append(AgentCandidate(
            url: homeDirectory.appendingPathComponent(devFallbackRelativePath),
            source: "开发目录"
        ))

        return candidates.first { isExecutable($0.url) }
    }
}
