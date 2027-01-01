import Foundation
@testable import TreeAgentDesktopCore

func testAgentLocator() {
    let home = URL(fileURLWithPath: "/Users/tester", isDirectory: true)
    let resources = URL(fileURLWithPath: "/Applications/TreeAgent.app/Contents/Resources", isDirectory: true)
    let envBinary = URL(fileURLWithPath: "/tmp/custom/treeagent")
    let bundledBinary = resources.appendingPathComponent("treeagent")
    let devBinary = home.appendingPathComponent("GithubProjects/TreeAgent/treeagent")

    runTest("环境变量最优先") {
        let executables = [envBinary.path, bundledBinary.path, devBinary.path]
        let candidate = AgentLocator.locate(
            environment: [AgentLocator.envKey: envBinary.path],
            bundleResourceURL: resources,
            homeDirectory: home,
            isExecutable: { executables.contains($0.path) }
        )
        Check.equal(candidate?.url, envBinary)
        Check.equal(candidate?.source, "环境变量 TREEAGENT_BIN")
    }

    runTest("空环境变量忽略") {
        let executables = [bundledBinary.path, devBinary.path]
        let candidate = AgentLocator.locate(
            environment: [AgentLocator.envKey: ""],
            bundleResourceURL: resources,
            homeDirectory: home,
            isExecutable: { executables.contains($0.path) }
        )
        Check.equal(candidate?.url, bundledBinary)
    }

    runTest("内置优先于开发目录") {
        let executables = [bundledBinary.path, devBinary.path]
        let candidate = AgentLocator.locate(
            environment: [:],
            bundleResourceURL: resources,
            homeDirectory: home,
            isExecutable: { executables.contains($0.path) }
        )
        Check.equal(candidate?.url, bundledBinary)
        Check.equal(candidate?.source, "App 内置")
    }

    runTest("没有内置时回退到开发目录") {
        let candidate = AgentLocator.locate(
            environment: [:],
            bundleResourceURL: resources,
            homeDirectory: home,
            isExecutable: { $0.path == devBinary.path }
        )
        Check.equal(candidate?.url, devBinary)
    }

    runTest("都不可执行时返回 nil") {
        let candidate = AgentLocator.locate(
            environment: [:],
            bundleResourceURL: resources,
            homeDirectory: home,
            isExecutable: { _ in false }
        )
        Check.expect(candidate == nil, "应该找不到可执行文件")
    }
}
