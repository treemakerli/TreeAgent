package config

import "sort"

// Provider 描述一个内置的模型接口。接口地址和密钥环境变量固定，用户只能改模型别名和密钥。
type Provider struct {
	ID               string
	BaseURL          string
	KeyEnv           string // 优先读取的固定环境变量名
	SupportsThinking bool   // 是否接受 thinking 和 reasoning_effort 参数
}

// 内置接口表。不开放用户自定义接口：适配逻辑写死在代码里，新增接口要改这里。
var providers = []Provider{
	{ID: "copilot", BaseURL: "https://copilot.tencent.com/v2", KeyEnv: "COPILOT_API_KEY"},
	{ID: "deepseek", BaseURL: "https://api.deepseek.com", KeyEnv: "DEEPSEEK_API_KEY", SupportsThinking: true},
}

// Providers 返回全部内置接口，按 ID 排序。
func Providers() []Provider {
	out := append([]Provider(nil), providers...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ProviderByID 查找内置接口。
func ProviderByID(id string) (Provider, bool) {
	for _, p := range providers {
		if p.ID == id {
			return p, true
		}
	}
	return Provider{}, false
}

// KeyEnvNames 返回全部接口的密钥环境变量名，bash 工具用它从子进程环境里剔除密钥。
func KeyEnvNames() []string {
	names := make([]string, len(providers))
	for i, p := range providers {
		names[i] = p.KeyEnv
	}
	sort.Strings(names)
	return names
}

// providerIDs 返回全部内置接口 ID，用于报错提示。
func providerIDs() []string {
	ids := make([]string, len(providers))
	for i, p := range providers {
		ids[i] = p.ID
	}
	sort.Strings(ids)
	return ids
}
