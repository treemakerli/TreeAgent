package acp

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/treemakerli/TreeAgent/internal/config"
	"github.com/treemakerli/TreeAgent/internal/llm"
)

const modelOptionID = "model"

// loadConfig 每次操作都重新读配置，命令行或其他进程改了别名和密钥也能立即看到。
func (s *Server) loadConfig() (*config.Config, *rpcError) {
	cfg, err := config.Load(s.ConfigPath)
	if err != nil {
		return nil, errorf(codeInternal, "%v", err)
	}
	return cfg, nil
}

// configOptions 生成会话配置项。currentValue 优先用 preferred 指定的别名，
// 否则找与快照和参数完全匹配的别名，都匹配不上就把快照本身作为合成选项。
func (s *Server) configOptions(cfg *config.Config, snapshot string, params llm.ModelParams, preferred string) []sessionConfigOption {
	names := cfg.ModelNames()
	options := make([]sessionConfigSelectOption, 0, len(names)+1)
	current := ""
	if _, ok := cfg.Models[preferred]; ok {
		current = preferred
	}
	for _, alias := range names {
		m := cfg.Models[alias]
		modelParams := llm.ModelParams{Thinking: m.Thinking, Effort: m.Effort}
		snap := llm.ModelSnapshot(m.Provider, m.Model)
		options = append(options, sessionConfigSelectOption{
			Value: alias,
			Name:  modelLabel(alias, snap, modelParams),
		})
		if current == "" && snap == snapshot && modelParams == params {
			current = alias
		}
	}
	if current == "" && snapshot != "" {
		current = snapshot
		options = append(options, sessionConfigSelectOption{Value: snapshot, Name: snapshot + paramsLabel(params)})
	}
	if current == "" && len(options) > 0 {
		current = options[0].Value
	}
	return []sessionConfigOption{{
		ID:           modelOptionID,
		Name:         "模型",
		Category:     "model",
		Type:         "select",
		CurrentValue: current,
		Options:      options,
	}}
}

// modelLabel 是下拉选项里显示的文字，例如 reviewer（deepseek/deepseek-v4-pro · thinking=enabled, effort=high）。
func modelLabel(alias, snapshot string, p llm.ModelParams) string {
	return fmt.Sprintf("%s（%s%s）", alias, snapshot, paramsLabel(p))
}

// paramsLabel 把显式参数拼成后缀，没有参数时为空。
func paramsLabel(p llm.ModelParams) string {
	var parts []string
	if p.Thinking != "" {
		parts = append(parts, "thinking="+p.Thinking)
	}
	if p.Effort != "" {
		parts = append(parts, "effort="+p.Effort)
	}
	if len(parts) == 0 {
		return ""
	}
	return " · " + strings.Join(parts, ", ")
}

// setConfigOption 处理 session/set_config_option，目前只支持切换模型（configId=model）。
// 修改立即写入会话库，下一轮任务生效。
func (s *Server) setConfigOption(raw json.RawMessage) (any, *rpcError) {
	var p setConfigOptionParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	if p.SessionID == "" || p.ConfigID == "" {
		return nil, errorf(codeInvalidParams, "缺少 sessionId 或 configId")
	}
	if p.ConfigID != modelOptionID {
		return nil, errorf(codeInvalidParams, "不支持的配置项 %q", p.ConfigID)
	}
	valueType := p.Value.Type
	if valueType == "" {
		valueType = p.Type
	}
	if valueType != "" && valueType != "select" {
		return nil, errorf(codeInvalidParams, "不支持的配置项值类型 %q", valueType)
	}
	cfg, rpcErr := s.loadConfig()
	if rpcErr != nil {
		return nil, rpcErr
	}
	resolved, err := cfg.ResolveValue(p.Value.Value)
	if err != nil {
		return nil, errorf(codeInvalidParams, "%v", err)
	}

	s.mu.Lock()
	open := s.sessions[p.SessionID]
	if open == nil {
		s.mu.Unlock()
		return nil, errorf(codeNotFound, "会话 %q 没有打开，请先调用 session/new 或 session/load", p.SessionID)
	}
	if open.cancel != nil {
		s.mu.Unlock()
		return nil, errorf(codeInvalidRequest, "会话正在执行任务，结束后才能切换模型")
	}
	err = open.UpdateModel(resolved.Snapshot(), resolved.Params())
	snapshot, params := open.Meta.Model, open.Meta.ModelParams
	s.mu.Unlock()
	if err != nil {
		return nil, errorf(codeInternal, "%v", err)
	}
	return setConfigOptionResult{
		ConfigOptions: s.configOptions(cfg, snapshot, params, resolved.Alias),
	}, nil
}

// notifyConfigOptions 把最新的模型选项推给所有已打开的会话。
// 别名表改了以后，客户端不用重新打开会话也能看到新的下拉项。
func (s *Server) notifyConfigOptions() {
	cfg, rpcErr := s.loadConfig()
	if rpcErr != nil {
		return
	}
	type target struct {
		id       string
		snapshot string
		params   llm.ModelParams
	}
	s.mu.Lock()
	targets := make([]target, 0, len(s.sessions))
	for id, open := range s.sessions {
		targets = append(targets, target{id: id, snapshot: open.Meta.Model, params: open.Meta.ModelParams})
	}
	s.mu.Unlock()
	for _, t := range targets {
		s.update(t.id, configOptionUpdate{
			SessionUpdate: "config_option_update",
			ConfigOptions: s.configOptions(cfg, t.snapshot, t.params, ""),
		})
	}
}

func modelsResult(cfg *config.Config) treeagentModelsResult {
	res := treeagentModelsResult{DefaultModel: cfg.DefaultModel, Models: []treeagentModelEntry{}}
	for _, alias := range cfg.ModelNames() {
		m := cfg.Models[alias]
		res.Models = append(res.Models, treeagentModelEntry{
			Alias: alias, Provider: m.Provider, Model: m.Model,
			Thinking: m.Thinking, Effort: m.Effort,
			Default: alias == cfg.DefaultModel,
		})
	}
	return res
}

func (s *Server) modelsList(json.RawMessage) (any, *rpcError) {
	cfg, rpcErr := s.loadConfig()
	if rpcErr != nil {
		return nil, rpcErr
	}
	return modelsResult(cfg), nil
}

func (s *Server) modelsSet(raw json.RawMessage) (any, *rpcError) {
	var p treeagentModelParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	cfg, rpcErr := s.loadConfig()
	if rpcErr != nil {
		return nil, rpcErr
	}
	if err := cfg.SetModel(p.Alias, config.Model{
		Provider: p.Provider, Model: p.Model, Thinking: p.Thinking, Effort: p.Effort,
	}); err != nil {
		return nil, errorf(codeInvalidParams, "%v", err)
	}
	s.notifyConfigOptions()
	return modelsResult(cfg), nil
}

func (s *Server) modelsDelete(raw json.RawMessage) (any, *rpcError) {
	var p treeagentAliasParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	cfg, rpcErr := s.loadConfig()
	if rpcErr != nil {
		return nil, rpcErr
	}
	if err := cfg.DeleteModel(p.Alias); err != nil {
		return nil, errorf(codeInvalidParams, "%v", err)
	}
	s.notifyConfigOptions()
	return modelsResult(cfg), nil
}

func (s *Server) modelsSetDefault(raw json.RawMessage) (any, *rpcError) {
	var p treeagentAliasParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	cfg, rpcErr := s.loadConfig()
	if rpcErr != nil {
		return nil, rpcErr
	}
	if err := cfg.SetDefaultModel(p.Alias); err != nil {
		return nil, errorf(codeInvalidParams, "%v", err)
	}
	s.notifyConfigOptions()
	return modelsResult(cfg), nil
}

func keysResult(cfg *config.Config) treeagentKeysResult {
	res := treeagentKeysResult{Keys: []treeagentKeyEntry{}}
	for _, p := range config.Providers() {
		res.Keys = append(res.Keys, treeagentKeyEntry{
			Provider: p.ID,
			Env:      p.KeyEnv,
			Source:   cfg.KeySource(p.ID),
		})
	}
	return res
}

func (s *Server) keysList(json.RawMessage) (any, *rpcError) {
	cfg, rpcErr := s.loadConfig()
	if rpcErr != nil {
		return nil, rpcErr
	}
	return keysResult(cfg), nil
}

func (s *Server) keysSet(raw json.RawMessage) (any, *rpcError) {
	var p treeagentKeySetParams
	if err := decode(raw, &p); err != nil {
		return nil, err
	}
	cfg, rpcErr := s.loadConfig()
	if rpcErr != nil {
		return nil, rpcErr
	}
	if err := cfg.SetKey(p.Provider, p.Key); err != nil {
		return nil, errorf(codeInvalidParams, "%v", err)
	}
	return keysResult(cfg), nil
}
