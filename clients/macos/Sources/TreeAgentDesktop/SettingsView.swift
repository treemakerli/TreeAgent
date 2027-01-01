import SwiftUI
import TreeAgentDesktopCore

/// 设置面板：模型别名管理与 API key 管理。
/// 所有操作都走 TreeAgent 的 `_treeagent/*` 扩展方法，配置仍只有 `~/.treeagent/config.json` 一份。
struct SettingsView: View {
    @ObservedObject var model: AgentModel
    @Environment(\.dismiss) private var dismiss

    @State private var editingAlias: String?
    @State private var alias = ""
    @State private var provider = "copilot"
    @State private var modelName = ""
    @State private var thinking = ""
    @State private var effort = ""
    @State private var keyInputs: [String: String] = [:]

    private static let fallbackProviders = ["copilot", "deepseek"]

    private var providerOptions: [String] {
        let loaded = model.keySettings?.keys.map(\.provider) ?? []
        var options: [String] = []
        for id in Self.fallbackProviders + loaded where !id.isEmpty && !options.contains(id) {
            options.append(id)
        }
        if !provider.isEmpty, !options.contains(provider) {
            options.append(provider)
        }
        return options
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack {
                Text("设置")
                    .font(.title2.bold())
                Spacer()
                Button("关闭") { dismiss() }
                    .keyboardShortcut(.cancelAction)
            }
            .padding(16)

            Divider()

            if model.phase != .ready {
                VStack(spacing: 10) {
                    ProgressView()
                    Text("等待 TreeAgent 启动…")
                        .foregroundStyle(.secondary)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                ScrollView {
                    VStack(alignment: .leading, spacing: 18) {
                        if let error = model.settingsError {
                            Label(error, systemImage: "exclamationmark.triangle.fill")
                                .font(.callout)
                                .foregroundStyle(.orange)
                                .textSelection(.enabled)
                                .frame(maxWidth: .infinity, alignment: .leading)
                        }
                        modelsSection
                        Divider()
                        keysSection
                        Text("配置保存在 ~/.treeagent/config.json，命令行与 App 共用；修改后立即生效，模型切换从下一轮任务开始生效。")
                            .font(.caption)
                            .foregroundStyle(.tertiary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .padding(16)
                }
            }
        }
        .frame(width: 640, height: 660)
        .task(id: model.phase) {
            if model.phase == .ready {
                await model.refreshSettings()
            }
        }
    }

    // MARK: 模型别名

    private var modelsSection: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Text("模型别名")
                    .font(.headline)
                Spacer()
                if let snapshot = model.modelSettings {
                    Text("默认：\(snapshot.defaultModel)")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
            }
            if let snapshot = model.modelSettings {
                if snapshot.models.isEmpty {
                    Text("还没有模型别名")
                        .font(.callout)
                        .foregroundStyle(.secondary)
                } else {
                    VStack(spacing: 0) {
                        ForEach(snapshot.models) { entry in
                            modelRow(entry, isDefault: entry.alias == snapshot.defaultModel)
                            if entry.id != snapshot.models.last?.id {
                                Divider()
                            }
                        }
                    }
                    .background(RoundedRectangle(cornerRadius: 8).stroke(Color.secondary.opacity(0.25)))
                }
            } else {
                Text("读取中…")
                    .font(.callout)
                    .foregroundStyle(.secondary)
            }
            modelForm
        }
    }

    private func modelRow(_ entry: ModelAliasEntry, isDefault: Bool) -> some View {
        HStack(alignment: .center, spacing: 8) {
            VStack(alignment: .leading, spacing: 2) {
                HStack(spacing: 6) {
                    Text(entry.alias)
                        .font(.callout.monospaced())
                        .fontWeight(.medium)
                    if isDefault {
                        Text("默认")
                            .font(.caption2)
                            .padding(.horizontal, 5)
                            .padding(.vertical, 1)
                            .background(Capsule().fill(Color.accentColor.opacity(0.18)))
                    }
                }
                Text(entry.detailText)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .truncationMode(.middle)
            }
            Spacer()
            if !isDefault {
                Button("设为默认") {
                    Task { await model.setDefaultModelAlias(entry.alias) }
                }
                .buttonStyle(.borderless)
            }
            Button("编辑") {
                beginEdit(entry)
            }
            .buttonStyle(.borderless)
            if !isDefault {
                Button("删除") {
                    Task {
                        if await model.deleteModelAlias(entry.alias), editingAlias == entry.alias {
                            resetForm()
                        }
                    }
                }
                .buttonStyle(.borderless)
                .foregroundStyle(.red)
            }
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 6)
    }

    private var modelForm: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 8) {
                Text(editingAlias == nil ? "新增别名" : "编辑别名 \(editingAlias ?? "")")
                    .font(.subheadline.weight(.medium))
                if editingAlias != nil {
                    Button("取消编辑") { resetForm() }
                        .buttonStyle(.borderless)
                        .font(.caption)
                }
            }
            formRow("别名") {
                TextField("如 deepseek", text: $alias)
                    .textFieldStyle(.roundedBorder)
                    .disabled(editingAlias != nil)
            }
            formRow("Provider") {
                Picker("", selection: $provider) {
                    ForEach(providerOptions, id: \.self) { id in
                        Text(id).tag(id)
                    }
                }
                .labelsHidden()
                .pickerStyle(.menu)
                .frame(width: 150, alignment: .leading)
            }
            formRow("模型名") {
                TextField("如 deepseek-flash", text: $modelName)
                    .textFieldStyle(.roundedBorder)
            }
            formRow("thinking") {
                HStack(spacing: 12) {
                    Picker("", selection: thinkingBinding) {
                        Text("不设置").tag("")
                        Text("enabled").tag("enabled")
                        Text("disabled").tag("disabled")
                    }
                    .labelsHidden()
                    .pickerStyle(.menu)
                    .frame(width: 120, alignment: .leading)

                    Text("effort")
                        .font(.callout)
                        .foregroundStyle(.secondary)
                    Picker("", selection: $effort) {
                        Text("不设置").tag("")
                        Text("low").tag("low")
                        Text("high").tag("high")
                        Text("max").tag("max")
                    }
                    .labelsHidden()
                    .pickerStyle(.menu)
                    .frame(width: 110, alignment: .leading)
                    .disabled(thinking == "disabled")
                    Spacer()
                }
            }
            Text("thinking / effort 只对支持推理的 provider（如 deepseek）生效；thinking=disabled 时不能设置 effort。")
                .font(.caption)
                .foregroundStyle(.tertiary)
                .fixedSize(horizontal: false, vertical: true)
            HStack {
                Spacer()
                Button(editingAlias == nil ? "添加别名" : "保存修改") {
                    Task {
                        let ok = await model.saveModelAlias(
                            alias: alias,
                            provider: provider,
                            model: modelName,
                            thinking: thinking,
                            effort: thinking == "disabled" ? "" : effort
                        )
                        if ok {
                            resetForm()
                        }
                    }
                }
                .buttonStyle(.borderedProminent)
                .disabled(
                    alias.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                        || modelName.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                )
            }
        }
    }

    private var thinkingBinding: Binding<String> {
        Binding(
            get: { thinking },
            set: { newValue in
                thinking = newValue
                if newValue == "disabled" {
                    effort = ""
                }
            }
        )
    }

    private func beginEdit(_ entry: ModelAliasEntry) {
        editingAlias = entry.alias
        alias = entry.alias
        provider = entry.provider
        modelName = entry.model
        thinking = entry.thinking ?? ""
        effort = entry.effort ?? ""
    }

    private func resetForm() {
        editingAlias = nil
        alias = ""
        modelName = ""
        thinking = ""
        effort = ""
    }

    // MARK: API 密钥

    private var keysSection: some View {
        VStack(alignment: .leading, spacing: 10) {
            Text("API 密钥")
                .font(.headline)
            if let snapshot = model.keySettings {
                VStack(spacing: 0) {
                    ForEach(snapshot.keys) { entry in
                        keyRow(entry)
                        if entry.id != snapshot.keys.last?.id {
                            Divider()
                        }
                    }
                }
                .background(RoundedRectangle(cornerRadius: 8).stroke(Color.secondary.opacity(0.25)))
            } else {
                Text("读取中…")
                    .font(.callout)
                    .foregroundStyle(.secondary)
            }
            Text("密钥只写入本机 ~/.treeagent/config.json，不会回显；环境变量优先于配置文件。")
                .font(.caption)
                .foregroundStyle(.tertiary)
        }
    }

    private func keyRow(_ entry: KeyEntry) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(spacing: 8) {
                Text(entry.provider)
                    .font(.callout.monospaced())
                    .fontWeight(.medium)
                Text(entry.env)
                    .font(.caption.monospaced())
                    .foregroundStyle(.secondary)
                Spacer()
                Text(entry.sourceText)
                    .font(.caption)
                    .foregroundStyle(entry.source.isEmpty ? .orange : .secondary)
            }
            HStack(spacing: 8) {
                SecureField("输入新的 API key", text: keyBinding(entry.provider))
                    .textFieldStyle(.roundedBorder)
                Button("保存") {
                    saveKey(for: entry.provider)
                }
                .disabled(
                    (keyInputs[entry.provider] ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                )
                if entry.source == "config" {
                    Button("删除") {
                        Task {
                            if await model.saveKey(provider: entry.provider, key: "") {
                                keyInputs[entry.provider] = ""
                            }
                        }
                    }
                    .foregroundStyle(.red)
                    .help("删除 config.json 里保存的密钥")
                }
            }
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
    }

    private func keyBinding(_ provider: String) -> Binding<String> {
        Binding(
            get: { keyInputs[provider] ?? "" },
            set: { keyInputs[provider] = $0 }
        )
    }

    private func saveKey(for provider: String) {
        let key = (keyInputs[provider] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !key.isEmpty else { return }
        Task {
            if await model.saveKey(provider: provider, key: key) {
                keyInputs[provider] = ""
            }
        }
    }

    // MARK: 行布局

    private func formRow<Content: View>(_ label: String, @ViewBuilder content: () -> Content) -> some View {
        HStack(alignment: .center, spacing: 8) {
            Text(label)
                .font(.callout)
                .foregroundStyle(.secondary)
                .frame(width: 68, alignment: .trailing)
            content()
        }
    }
}
