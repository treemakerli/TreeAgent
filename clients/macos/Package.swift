// swift-tools-version: 6.0
import PackageDescription

let package = Package(
    name: "TreeAgentDesktop",
    platforms: [.macOS(.v14)],
    products: [
        .executable(name: "TreeAgentDesktop", targets: ["TreeAgentDesktop"]),
        .executable(name: "TreeAgentCoreTests", targets: ["TreeAgentDesktopCoreTests"]),
        .executable(name: "TreeAgentSmoke", targets: ["TreeAgentSmoke"]),
    ],
    dependencies: [
        // 固定 revision，避免上游改动导致壳子突然编不过；升级时显式改这里。
        .package(
            url: "https://github.com/wiedymi/swift-acp.git",
            revision: "9498537769d1309b6519fbb87d0c22fcf9317f3e"
        ),
    ],
    targets: [
        .target(
            name: "TreeAgentDesktopCore",
            dependencies: [
                .product(name: "ACP", package: "swift-acp"),
                .product(name: "ACPModel", package: "swift-acp"),
            ],
            path: "Sources/TreeAgentDesktopCore"
        ),
        .executableTarget(
            name: "TreeAgentDesktop",
            dependencies: [
                "TreeAgentDesktopCore",
                .product(name: "ACPModel", package: "swift-acp"),
            ],
            path: "Sources/TreeAgentDesktop"
        ),
        // 不依赖 XCTest / Swift Testing：只装了 Command Line Tools 的机器也能跑。
        .executableTarget(
            name: "TreeAgentDesktopCoreTests",
            dependencies: [
                "TreeAgentDesktopCore",
                .product(name: "ACPModel", package: "swift-acp"),
            ],
            path: "Tests/TreeAgentDesktopCoreTests"
        ),
        // 对着真实 treeagent 进程跑冒烟：启动 + initialize + 新建会话 + 可选重放历史。
        .executableTarget(
            name: "TreeAgentSmoke",
            dependencies: [
                "TreeAgentDesktopCore",
                .product(name: "ACPModel", package: "swift-acp"),
            ],
            path: "Tests/Smoke"
        ),
    ],
    swiftLanguageModes: [.v5]
)
