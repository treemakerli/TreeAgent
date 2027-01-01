import Foundation
import ACPModel
@testable import TreeAgentDesktopCore

private let sampleConfigOptionsJSON = """
{
  "id": "model",
  "name": "模型",
  "category": "model",
  "type": "select",
  "currentValue": "default",
  "options": [
    {"value": "default", "name": "default（copilot/deepseek-v4.1-flash-ioa）"},
    {"value": "deepseek", "name": "deepseek（deepseek/deepseek-flash · thinking=enabled）"}
  ]
}
"""

private let sampleModelsJSON = """
{
  "defaultModel": "default",
  "models": [
    {"alias": "default", "provider": "copilot", "model": "deepseek-v4.1-flash-ioa", "default": true},
    {"alias": "reviewer", "provider": "deepseek", "model": "deepseek-v4-pro", "thinking": "enabled", "effort": "high", "default": false}
  ]
}
"""

private let sampleKeysJSON = """
{
  "keys": [
    {"provider": "copilot", "env": "COPILOT_API_KEY", "source": "config"},
    {"provider": "deepseek", "env": "DEEPSEEK_API_KEY", "source": "env"},
    {"provider": "other", "env": "OTHER_API_KEY", "source": ""}
  ]
}
"""

func testSessionConfigOptions() throws {
    let option = try JSONDecoder().decode(SessionConfigOption.self, from: Data(sampleConfigOptionsJSON.utf8))
    Check.equal(option.id.value, "model", "配置项 id")
    Check.equal(option.name, "模型", "配置项名称")
    Check.equal(option.category, "model", "配置项 category")

    Check.expect(SessionConfigOptions.model(in: [option]) != nil, "应找到 model 配置项")
    Check.expect(SessionConfigOptions.model(in: []) == nil, "空列表找不到 model 配置项")

    Check.equal(SessionConfigOptions.currentValue(of: option), "default", "当前值")
    let choices = SessionConfigOptions.choices(of: option)
    Check.equal(choices.map(\.value.value), ["default", "deepseek"], "选项值")
    Check.equal(
        SessionConfigOptions.currentLabel(of: option),
        "default（copilot/deepseek-v4.1-flash-ioa）",
        "当前标签"
    )

    Check.equal(SessionConfigOptions.shortLabel("default（copilot/deepseek-v4.1-flash-ioa）"), "default", "短标签取别名")
    Check.equal(SessionConfigOptions.shortLabel("copilot/deepseek-v4.1-flash-ioa"), "copilot/deepseek-v4.1-flash-ioa", "没有括号原样返回")
    Check.equal(SessionConfigOptions.shortLabel("（无别名）"), "（无别名）", "括号开头原样返回")

    let booleanOption = SessionConfigOption(
        id: SessionConfigId("other"),
        name: "其他",
        kind: .boolean(SessionConfigBoolean(currentValue: true))
    )
    Check.expect(SessionConfigOptions.select(of: booleanOption) == nil, "boolean 项没有 select")
    Check.expect(SessionConfigOptions.currentValue(of: booleanOption) == nil, "boolean 项没有当前值")
    Check.equal(SessionConfigOptions.choices(of: booleanOption).count, 0, "boolean 项没有选项")

    // 当前值不在选项里（比如别名被删后 TreeAgent 给的快照合成项在旧列表里）时退回 value
    let stale = SessionConfigOption(
        id: SessionConfigId("model"),
        name: "模型",
        kind: .select(SessionConfigSelect(
            currentValue: SessionConfigValueId("deepseek/deepseek-v4-pro"),
            options: .ungrouped([
                SessionConfigSelectOption(value: SessionConfigValueId("default"), name: "default（copilot/…）")
            ])
        ))
    )
    Check.equal(SessionConfigOptions.currentLabel(of: stale), "deepseek/deepseek-v4-pro", "找不到选项时退回 value")

    // 分组选项也能摊平
    let grouped = SessionConfigOption(
        id: SessionConfigId("model"),
        name: "模型",
        kind: .select(SessionConfigSelect(
            currentValue: SessionConfigValueId("a"),
            options: .grouped([
                SessionConfigSelectGroup(group: SessionConfigGroupId("g1"), name: "g1", options: [
                    SessionConfigSelectOption(value: SessionConfigValueId("a"), name: "A"),
                ]),
                SessionConfigSelectGroup(group: SessionConfigGroupId("g2"), name: "g2", options: [
                    SessionConfigSelectOption(value: SessionConfigValueId("b"), name: "B"),
                ]),
            ])
        ))
    )
    Check.equal(SessionConfigOptions.choices(of: grouped).map(\.value.value), ["a", "b"], "grouped 选项摊平")
    Check.equal(SessionConfigOptions.currentLabel(of: grouped), "A", "grouped 当前标签")
}

func testConfigOptionUpdateDecoding() throws {
    let json = """
    {
      "sessionId": "s1",
      "update": {
        "sessionUpdate": "config_option_update",
        "configOptions": [\(sampleConfigOptionsJSON.replacingOccurrences(of: "\n", with: ""))]
      }
    }
    """
    let replayed = try JSONDecoder().decode(ReplayedUpdate.self, from: Data(json.utf8))
    Check.equal(replayed.sessionId.value, "s1", "sessionId")
    Check.expect(replayed.traceId == nil, "config_option_update 没有 traceId")
    guard case .configOptionUpdate(let options) = replayed.update else {
        Check.fail("应解码为 config_option_update")
        return
    }
    Check.equal(options.count, 1, "configOptions 数量")
    Check.equal(SessionConfigOptions.currentLabel(of: options[0]), "default（copilot/deepseek-v4.1-flash-ioa）", "当前标签")
}

func testModelSettingsDecoding() throws {
    let snapshot = try JSONDecoder().decode(ModelsSnapshot.self, from: Data(sampleModelsJSON.utf8))
    Check.equal(snapshot.defaultModel, "default", "defaultModel")
    Check.equal(snapshot.models.map(\.alias), ["default", "reviewer"], "别名顺序")
    Check.equal(snapshot.models[0].isDefault, true, "default 标记")
    Check.equal(snapshot.models[1].isDefault, false, "非默认标记")
    Check.equal(snapshot.models[1].provider, "deepseek", "provider")
    Check.equal(snapshot.models[1].model, "deepseek-v4-pro", "model")
    Check.equal(snapshot.models[1].thinking, "enabled", "thinking")
    Check.equal(snapshot.models[1].effort, "high", "effort")
    Check.equal(snapshot.models[0].thinking, nil, "未设置 thinking 为 nil")
    Check.equal(snapshot.models[0].detailText, "copilot/deepseek-v4.1-flash-ioa", "无参数详情")
    Check.equal(snapshot.models[1].detailText, "deepseek/deepseek-v4-pro · thinking=enabled, effort=high", "带参数详情")
    Check.equal(ModelAliasEntry.paramsText(thinking: nil, effort: "low"), "effort=low", "只有 effort")
    Check.equal(ModelAliasEntry.paramsText(thinking: nil, effort: nil), nil, "都没有参数")

    let keys = try JSONDecoder().decode(KeysSnapshot.self, from: Data(sampleKeysJSON.utf8))
    Check.equal(keys.keys.map(\.provider), ["copilot", "deepseek", "other"], "provider 列表")
    Check.equal(keys.keys[0].sourceText, "已设置（config.json）", "config 来源文案")
    Check.equal(keys.keys[1].sourceText, "已设置（环境变量 DEEPSEEK_API_KEY 优先）", "env 来源文案")
    Check.equal(keys.keys[2].sourceText, "未设置", "未设置文案")
    Check.equal(keys.keys[1].env, "DEEPSEEK_API_KEY", "env 名")
}

func testExtensionParamsEncoding() throws {
    func encode<P: Encodable>(_ value: P) throws -> [String: String] {
        let data = try JSONEncoder().encode(value)
        return try JSONDecoder().decode([String: String].self, from: data)
    }
    Check.equal(try encode(EmptyParams()), [:], "空参数编码为 {}")

    let modelParams = try encode(ModelSetParams(
        alias: "reviewer",
        provider: "deepseek",
        model: "deepseek-v4-pro",
        thinking: "enabled",
        effort: "high"
    ))
    Check.equal(modelParams, [
        "alias": "reviewer",
        "provider": "deepseek",
        "model": "deepseek-v4-pro",
        "thinking": "enabled",
        "effort": "high",
    ], "models/set 参数键名")

    let clearParams = try encode(ModelSetParams(
        alias: "default",
        provider: "copilot",
        model: "deepseek-v4.1-flash-ioa",
        thinking: "",
        effort: ""
    ))
    Check.equal(clearParams["thinking"], "", "thinking 空串也要发送")
    Check.equal(clearParams["effort"], "", "effort 空串也要发送")

    Check.equal(try encode(AliasParams(alias: "default")), ["alias": "default"], "alias 参数")
    Check.equal(
        try encode(KeySetParams(provider: "deepseek", key: "")),
        ["provider": "deepseek", "key": ""],
        "keys/set 空 key 也发送（表示删除）"
    )
}
