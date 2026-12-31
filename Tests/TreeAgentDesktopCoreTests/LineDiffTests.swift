import Foundation
@testable import TreeAgentDesktopCore

func testLineDiff() {
    runTest("新文件全部是新增") {
        let lines = LineDiff.diff(old: nil, new: "a\nb")
        Check.equal(lines, [
            DiffLine(kind: .added, text: "a"),
            DiffLine(kind: .added, text: "b"),
        ])
    }

    runTest("空旧文本当作新文件") {
        let lines = LineDiff.diff(old: "", new: "hello\n")
        Check.equal(lines, [DiffLine(kind: .added, text: "hello")])
    }

    runTest("完全相同全部是上下文") {
        let text = "a\nb\nc\n"
        let lines = LineDiff.diff(old: text, new: text)
        Check.equal(lines, [
            DiffLine(kind: .context, text: "a"),
            DiffLine(kind: .context, text: "b"),
            DiffLine(kind: .context, text: "c"),
        ])
    }

    runTest("替换中间一行") {
        let lines = LineDiff.diff(old: "a\nb\nc\n", new: "a\nB\nc\n")
        Check.equal(lines, [
            DiffLine(kind: .context, text: "a"),
            DiffLine(kind: .removed, text: "b"),
            DiffLine(kind: .added, text: "B"),
            DiffLine(kind: .context, text: "c"),
        ])
    }

    runTest("插入一行是最小 diff") {
        let lines = LineDiff.diff(old: "a\nc\n", new: "a\nb\nc\n")
        Check.equal(lines, [
            DiffLine(kind: .context, text: "a"),
            DiffLine(kind: .added, text: "b"),
            DiffLine(kind: .context, text: "c"),
        ])
    }

    runTest("删除一行") {
        let lines = LineDiff.diff(old: "a\nb\nc\n", new: "a\nc\n")
        Check.equal(lines, [
            DiffLine(kind: .context, text: "a"),
            DiffLine(kind: .removed, text: "b"),
            DiffLine(kind: .context, text: "c"),
        ])
    }

    runTest("新内容为空时全部删除") {
        let lines = LineDiff.diff(old: "a\nb\n", new: "")
        Check.equal(lines, [
            DiffLine(kind: .removed, text: "a"),
            DiffLine(kind: .removed, text: "b"),
        ])
    }
}
