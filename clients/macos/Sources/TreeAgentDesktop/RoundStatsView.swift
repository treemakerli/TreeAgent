import SwiftUI
import AppKit
import TreeAgentDesktopCore

/// 每轮对话右下方的「本轮统计」按钮：点击才调 `session/stats`，结果展开在该轮下面。
struct RoundStatsSection: View {
    @ObservedObject var model: AgentModel
    let traceId: String

    private var state: StatsState? {
        model.statsState[traceId]
    }

    private var expanded: Bool {
        if case .loaded? = state { return true }
        return false
    }

    var body: some View {
        VStack(alignment: .trailing, spacing: 8) {
            Button {
                model.toggleStats(traceId: traceId)
            } label: {
                Label(expanded ? "收起统计" : "本轮统计", systemImage: "chart.bar.xaxis")
                    .font(.caption)
            }
            .buttonStyle(.bordered)
            .controlSize(.small)
            .fixedSize()
            .help("调用 session/stats 查看这一轮的耗时、模型请求、工具和时间线")

            switch state {
            case .loading?:
                HStack(spacing: 6) {
                    ProgressView()
                        .controlSize(.small)
                    Text("查询本轮统计…")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
            case .failed(let message)?:
                Text("统计查询失败：\(message)")
                    .font(.caption)
                    .foregroundStyle(.red)
                    .textSelection(.enabled)
            case .loaded(let stats)?:
                RoundStatsCard(stats: stats)
            case nil:
                EmptyView()
            }
        }
        .frame(maxWidth: .infinity, alignment: .trailing)
    }
}

struct RoundStatsCard: View {
    let stats: RunStats

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            VStack(alignment: .leading, spacing: 3) {
                ForEach(Array(StatsText.overview(stats).enumerated()), id: \.offset) { _, line in
                    Text(line)
                        .font(.caption)
                        .monospacedDigit()
                        .fixedSize(horizontal: false, vertical: true)
                }
            }

            if !stats.rounds.isEmpty {
                section("模型请求（\(stats.rounds.count)）") {
                    ForEach(stats.rounds, id: \.index) { round in
                        Text(StatsText.roundSummary(round))
                            .font(.caption)
                            .monospacedDigit()
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
            }

            if !stats.tools.isEmpty {
                section("工具（\(stats.tools.count)）") {
                    ForEach(Array(stats.tools.enumerated()), id: \.offset) { _, tool in
                        Text(StatsText.toolSummary(tool))
                            .font(.caption)
                            .monospacedDigit()
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
            }

            if !stats.spans.isEmpty {
                section("时间线（\(stats.spans.count)）") {
                    let depths = StatsText.spanDepths(stats.spans)
                    ForEach(Array(stats.spans.enumerated()), id: \.offset) { index, span in
                        spanRow(span, depth: depths[index])
                    }
                }
            }
        }
        .padding(12)
        .frame(maxWidth: 680, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 10).fill(Color(nsColor: .controlBackgroundColor)))
        .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color.secondary.opacity(0.22)))
        .textSelection(.enabled)
    }

    @ViewBuilder
    private func section<Content: View>(
        _ title: String,
        @ViewBuilder content: () -> Content
    ) -> some View {
        VStack(alignment: .leading, spacing: 3) {
            Text(title)
                .font(.caption2.weight(.semibold))
                .foregroundStyle(.secondary)
            content()
        }
    }

    private func spanRow(_ span: SpanStat, depth: Int) -> some View {
        HStack(spacing: 8) {
            Text(StatsText.ms(span.offsetMs))
                .font(.caption2)
                .monospacedDigit()
                .foregroundStyle(.secondary)
                .frame(width: 72, alignment: .trailing)
            Text(String(repeating: "  ", count: depth) + "\(span.kind) \(span.name)")
                .font(.caption)
                .lineLimit(1)
            Spacer(minLength: 8)
            Text(StatsText.ms(span.durationMs))
                .font(.caption2)
                .monospacedDigit()
            Text(span.status)
                .font(.caption2)
                .foregroundStyle(statusColor(span.status))
        }
    }

    private func statusColor(_ status: String) -> Color {
        switch status {
        case "ok": return .secondary
        case "error": return .red
        case "cancelled": return .orange
        default: return .secondary
        }
    }
}
