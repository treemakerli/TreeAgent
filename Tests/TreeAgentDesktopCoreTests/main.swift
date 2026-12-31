import Foundation

runTest("AgentLocator") {
    testAgentLocator()
}
runTest("LineDiff") {
    testLineDiff()
}
runTest("ChatReducer") {
    testChatReducer()
}
runTest("PermissionOutcome") {
    testPermissionOutcome()
}
runTest("DisplayHelpers") {
    testDisplayHelpers()
}
runTest("PromptSummary") {
    testPromptSummary()
}
runTest("ReplayedUpdate") {
    testReplayedUpdate()
}
runTest("ChatRounds") {
    testChatRounds()
}
runTest("SessionStatsDecoding") {
    testSessionStatsDecoding()
}
runTest("StatsText") {
    testStatsText()
}
runTest("SessionConfigOptions") {
    try testSessionConfigOptions()
}
runTest("ConfigOptionUpdateDecoding") {
    try testConfigOptionUpdateDecoding()
}
runTest("ModelSettingsDecoding") {
    try testModelSettingsDecoding()
}
runTest("ExtensionParamsEncoding") {
    try testExtensionParamsEncoding()
}

if Check.failures.isEmpty {
    print("全部通过：\(Check.checks) 个断言")
    exit(0)
} else {
    print("失败 \(Check.failures.count) 个（共 \(Check.checks) 个断言）：")
    for failure in Check.failures {
        print("  - \(failure)")
    }
    exit(1)
}
