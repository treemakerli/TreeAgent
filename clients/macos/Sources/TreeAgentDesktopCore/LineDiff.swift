import Foundation

public enum DiffLineKind: Equatable, Sendable {
    case context
    case added
    case removed
}

public struct DiffLine: Equatable, Sendable {
    public let kind: DiffLineKind
    public let text: String

    public init(kind: DiffLineKind, text: String) {
        self.kind = kind
        self.text = text
    }

    public var prefix: String {
        switch kind {
        case .context: return "  "
        case .added: return "+ "
        case .removed: return "- "
        }
    }
}

/// 按行做简单的 LCS diff，给 write/edit 的 diff 内容上色用。
public enum LineDiff {
    /// 超过这个规模的输入退化为“全删 + 全增”，避免 DP 占用过多内存。
    static let maxCells = 4_000_000

    public static func diff(old: String?, new: String) -> [DiffLine] {
        let newLines = splitLines(new)
        guard let old, !old.isEmpty else {
            return newLines.map { DiffLine(kind: .added, text: $0) }
        }
        let oldLines = splitLines(old)

        guard !oldLines.isEmpty else {
            return newLines.map { DiffLine(kind: .added, text: $0) }
        }
        guard oldLines.count * newLines.count <= maxCells else {
            return oldLines.map { DiffLine(kind: .removed, text: $0) }
                + newLines.map { DiffLine(kind: .added, text: $0) }
        }

        // lcs[i][j] = oldLines[i...] 与 newLines[j...] 的最长公共子序列长度
        let n = oldLines.count
        let m = newLines.count
        var lcs = [[Int32]](repeating: [Int32](repeating: 0, count: m + 1), count: n + 1)
        for i in stride(from: n - 1, through: 0, by: -1) {
            for j in stride(from: m - 1, through: 0, by: -1) {
                if oldLines[i] == newLines[j] {
                    lcs[i][j] = lcs[i + 1][j + 1] + 1
                } else {
                    lcs[i][j] = max(lcs[i + 1][j], lcs[i][j + 1])
                }
            }
        }

        var result: [DiffLine] = []
        result.reserveCapacity(n + m)
        var i = 0
        var j = 0
        while i < n && j < m {
            if oldLines[i] == newLines[j] {
                result.append(DiffLine(kind: .context, text: oldLines[i]))
                i += 1
                j += 1
            } else if lcs[i + 1][j] >= lcs[i][j + 1] {
                result.append(DiffLine(kind: .removed, text: oldLines[i]))
                i += 1
            } else {
                result.append(DiffLine(kind: .added, text: newLines[j]))
                j += 1
            }
        }
        while i < n {
            result.append(DiffLine(kind: .removed, text: oldLines[i]))
            i += 1
        }
        while j < m {
            result.append(DiffLine(kind: .added, text: newLines[j]))
            j += 1
        }
        return result
    }

    static func splitLines(_ text: String) -> [String] {
        guard !text.isEmpty else { return [] }
        var lines = text.components(separatedBy: "\n")
        if lines.last == "" {
            lines.removeLast()
        }
        return lines
    }
}
