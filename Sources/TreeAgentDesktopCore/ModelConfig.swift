import Foundation
import ACPModel

// MARK: - 会话配置项（模型下拉）

/// TreeAgent 通过 ACP `configOptions` 暴露的模型下拉。
///
/// 结构（见 TreeAgent docs/protocol.md「模型与配置项」）：
/// `{id: "model", name: "模型", category: "model", type: "select", currentValue, options: [{value, name}]}`。
public enum SessionConfigOptions {
    public static let modelID = "model"

    /// 从 `configOptions` 里找模型配置项。
    public static func model(in options: [SessionConfigOption]) -> SessionConfigOption? {
        options.first { $0.id.value == modelID }
    }

    /// 取 select 类型的配置；boolean 等其他类型返回 nil。
    public static func select(of option: SessionConfigOption) -> SessionConfigSelect? {
        if case .select(let select) = option.kind {
            return select
        }
        return nil
    }

    public static func currentValue(of option: SessionConfigOption) -> String? {
        select(of: option)?.currentValue.value
    }

    /// 下拉里的全部选项（分组的会摊平）。
    public static func choices(of option: SessionConfigOption) -> [SessionConfigSelectOption] {
        guard let select = select(of: option) else { return [] }
        switch select.options {
        case .ungrouped(let options):
            return options
        case .grouped(let groups):
            return groups.flatMap(\.options)
        }
    }

    /// 当前选中项显示的名字（别名 + provider/model + 参数），找不到对应选项时退回 value。
    public static func currentLabel(of option: SessionConfigOption) -> String? {
        guard let value = currentValue(of: option) else { return nil }
        return choices(of: option).first(where: { $0.value.value == value })?.name ?? value
    }

    /// 下拉按钮上只显示别名："default（copilot/…）" → "default"；没有括号时原样返回。
    public static func shortLabel(_ label: String) -> String {
        guard let index = label.firstIndex(of: "（") else { return label }
        let head = label[..<index]
        return head.isEmpty ? label : String(head)
    }
}

// MARK: - 模型别名（_treeagent/models/*）

/// `_treeagent/models/list` 返回里的一个别名。
public struct ModelAliasEntry: Decodable, Equatable, Sendable, Identifiable {
    public let alias: String
    public let provider: String
    public let model: String
    public let thinking: String?
    public let effort: String?
    public let isDefault: Bool

    public var id: String { alias }

    enum CodingKeys: String, CodingKey {
        case alias, provider, model, thinking, effort
        case isDefault = "default"
    }

    /// 与 TreeAgent 下拉文案一致："deepseek/deepseek-flash · thinking=enabled, effort=high"。
    public var detailText: String {
        var text = "\(provider)/\(model)"
        if let params = Self.paramsText(thinking: thinking, effort: effort) {
            text += " · \(params)"
        }
        return text
    }

    /// 把显式参数拼成 "thinking=enabled, effort=high"；都没设置时返回 nil。
    public static func paramsText(thinking: String?, effort: String?) -> String? {
        var parts: [String] = []
        if let thinking, !thinking.isEmpty {
            parts.append("thinking=\(thinking)")
        }
        if let effort, !effort.isEmpty {
            parts.append("effort=\(effort)")
        }
        return parts.isEmpty ? nil : parts.joined(separator: ", ")
    }
}

public struct ModelsSnapshot: Decodable, Equatable, Sendable {
    public let defaultModel: String
    public let models: [ModelAliasEntry]
}

// MARK: - API key 状态（_treeagent/keys/*）

/// `_treeagent/keys/list` 返回里的一个 provider。只给来源，不返回明文。
public struct KeyEntry: Decodable, Equatable, Sendable, Identifiable {
    public let provider: String
    public let env: String
    public let source: String // env | config | ""（未配置）

    public var id: String { provider }

    public var sourceText: String {
        switch source {
        case "env":
            return "已设置（环境变量 \(env) 优先）"
        case "config":
            return "已设置（config.json）"
        default:
            return "未设置"
        }
    }
}

public struct KeysSnapshot: Decodable, Equatable, Sendable {
    public let keys: [KeyEntry]
}

// MARK: - 扩展方法参数

struct EmptyParams: Encodable {}

/// `_treeagent/models/set` 的参数。thinking / effort 传空串表示不设置。
struct ModelSetParams: Encodable, Equatable {
    let alias: String
    let provider: String
    let model: String
    let thinking: String
    let effort: String
}

struct AliasParams: Encodable, Equatable {
    let alias: String
}

/// `_treeagent/keys/set` 的参数。key 传空串表示删除 config.json 里的密钥。
struct KeySetParams: Encodable, Equatable {
    let provider: String
    let key: String
}
