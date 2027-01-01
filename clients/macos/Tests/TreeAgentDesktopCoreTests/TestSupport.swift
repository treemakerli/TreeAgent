import Foundation

enum Check {
    static var checks = 0
    static var failures: [String] = []

    static func expect(
        _ condition: Bool,
        _ message: String = "",
        file: String = #fileID,
        line: Int = #line
    ) {
        checks += 1
        if !condition {
            failures.append("\(file):\(line): \(message)")
        }
    }

    static func equal<T: Equatable>(
        _ actual: T,
        _ expected: T,
        _ message: String = "",
        file: String = #fileID,
        line: Int = #line
    ) {
        let prefix = message.isEmpty ? "" : "\(message)："
        expect(actual == expected, "\(prefix)期望 \(expected)，实际 \(actual)", file: file, line: line)
    }

    static func fail(_ message: String, file: String = #fileID, line: Int = #line) {
        expect(false, message, file: file, line: line)
    }
}

func runTest(_ name: String, _ body: () throws -> Void) {
    do {
        try body()
    } catch {
        Check.fail("\(name) 抛出异常：\(error)")
    }
}
