// Package config 负责读写 ~/.treeagent/config.json：模型别名和接口密钥。
// 密钥只来自固定环境变量或配置文件，不写回进程环境，避免被 bash 工具的子进程继承。
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/treemakerli/TreeAgent/internal/llm"
)

// Model 是一个模型别名对应的接口、模型名和显式参数。
// thinking 和 effort 留空表示用接口默认值，请求里不带这两个字段。
type Model struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Thinking string `json:"thinking,omitempty"` // enabled | disabled
	Effort   string `json:"effort,omitempty"`   // low | high | max
}

// Config 是 config.json 的内容。
type Config struct {
	DefaultModel string            `json:"default_model"` // 不传 -model 时用的别名
	Models       map[string]Model  `json:"models"`
	Keys         map[string]string `json:"keys,omitempty"` // provider → API key

	path string
}

// Resolved 是把别名解析后的模型，可直接写进会话快照。
type Resolved struct {
	Alias    string
	Provider string
	Model    string
	Thinking string
	Effort   string
}

// Snapshot 返回存进 sessions.model 的快照 provider/model。
func (r Resolved) Snapshot() string { return llm.ModelSnapshot(r.Provider, r.Model) }

// Params 返回存进 sessions.model_params 的参数快照。
func (r Resolved) Params() llm.ModelParams {
	return llm.ModelParams{Thinking: r.Thinking, Effort: r.Effort}
}

// Home 是 TreeAgent 的数据目录，默认 ~/.treeagent。
func Home() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".treeagent"), nil
}

// Path 返回数据目录下的配置文件路径。
func Path(home string) string { return filepath.Join(home, "config.json") }

func defaultConfig(path string) *Config {
	return &Config{
		DefaultModel: "default",
		Models: map[string]Model{
			"default": {Provider: "copilot", Model: "deepseek-v4.1-flash-ioa"},
		},
		Keys: map[string]string{},
		path: path,
	}
}

// Load 读取配置文件，不存在时创建默认配置（0600）。
func Load(path string) (*Config, error) {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		c := defaultConfig(path)
		if err := c.save(); err != nil {
			return nil, err
		}
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s 含密钥但其他用户可访问，请执行 chmod 600 %s", path, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Config{path: path}
	if err := json.Unmarshal(data, c); err != nil {
		return nil, fmt.Errorf("解析 %s 失败: %w", path, err)
	}
	if err := c.normalize(); err != nil {
		return nil, fmt.Errorf("%s 配置有误: %w", path, err)
	}
	return c, nil
}

// normalize 补默认值并校验全部字段，任何改动配置的入口都要先通过这里。
func (c *Config) normalize() error {
	if c.Keys == nil {
		c.Keys = map[string]string{}
	}
	if c.Models == nil {
		c.Models = map[string]Model{}
	}
	if strings.TrimSpace(c.DefaultModel) == "" {
		c.DefaultModel = "default"
	}
	if len(c.Models) == 0 {
		return errors.New("models 不能为空，至少要有 default")
	}
	for alias, m := range c.Models {
		if err := validateAlias(alias); err != nil {
			return err
		}
		if err := validateModel(m); err != nil {
			return fmt.Errorf("模型 %q: %w", alias, err)
		}
	}
	if _, ok := c.Models[c.DefaultModel]; !ok {
		return fmt.Errorf("default_model 指向的模型 %q 不存在", c.DefaultModel)
	}
	for provider, key := range c.Keys {
		if _, ok := ProviderByID(provider); !ok {
			return fmt.Errorf("keys 里有未知的 provider %q", provider)
		}
		if strings.TrimSpace(key) == "" {
			delete(c.Keys, provider)
		}
	}
	return nil
}

func validateAlias(alias string) error {
	if strings.TrimSpace(alias) == "" {
		return errors.New("模型别名不能为空")
	}
	if strings.ContainsAny(alias, "/ \t\r\n") {
		return fmt.Errorf("模型别名 %q 不能包含斜杠或空白", alias)
	}
	return nil
}

func validateModel(m Model) error {
	provider, ok := ProviderByID(m.Provider)
	if !ok {
		return fmt.Errorf("未知的 provider %q：内置支持 %s", m.Provider, strings.Join(providerIDs(), "、"))
	}
	if strings.TrimSpace(m.Model) == "" {
		return errors.New("model 不能为空")
	}
	switch m.Thinking {
	case "", "enabled", "disabled":
	default:
		return fmt.Errorf("thinking 只能是 enabled 或 disabled，收到 %q", m.Thinking)
	}
	if (m.Thinking != "" || m.Effort != "") && !provider.SupportsThinking {
		return fmt.Errorf("provider %s 不支持 thinking 和 effort", provider.ID)
	}
	switch m.Effort {
	case "", "low", "high", "max":
	default:
		return fmt.Errorf("effort 只能是 low、high 或 max，收到 %q", m.Effort)
	}
	if m.Thinking == "disabled" && m.Effort != "" {
		return errors.New("thinking 为 disabled 时不能设置 effort")
	}
	return nil
}

// save 先写临时文件再改名，避免写到一半留下损坏的配置。
func (c *Config) save() error {
	if c.Keys == nil {
		c.Keys = map[string]string{}
	}
	if c.Models == nil {
		c.Models = map[string]Model{}
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')

	dir := filepath.Dir(c.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*.json")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, c.path)
}

// ModelNames 返回全部模型别名，按字母排序。
func (c *Config) ModelNames() []string {
	names := make([]string, 0, len(c.Models))
	for alias := range c.Models {
		names = append(names, alias)
	}
	sort.Strings(names)
	return names
}

// Resolve 把别名解析成模型。别名留空时用 default_model。
func (c *Config) Resolve(alias string) (Resolved, error) {
	if alias == "" {
		alias = c.DefaultModel
	}
	m, ok := c.Models[alias]
	if !ok {
		return Resolved{}, fmt.Errorf("模型 %q 不存在：可用 %s", alias, strings.Join(c.ModelNames(), "、"))
	}
	return resolved(alias, m), nil
}

// ResolveValue 接受模型别名，也接受 provider/model 快照（切换会话模型时客户端可能传快照）。
func (c *Config) ResolveValue(value string) (Resolved, error) {
	if m, ok := c.Models[value]; ok {
		return resolved(value, m), nil
	}
	if provider, model := llm.SplitModel(value); provider != "" && model != "" {
		if _, ok := ProviderByID(provider); ok {
			return Resolved{Alias: value, Provider: provider, Model: model}, nil
		}
	}
	return Resolved{}, fmt.Errorf("模型 %q 不存在：可用 %s", value, strings.Join(c.ModelNames(), "、"))
}

func resolved(alias string, m Model) Resolved {
	return Resolved{Alias: alias, Provider: m.Provider, Model: m.Model, Thinking: m.Thinking, Effort: m.Effort}
}

// SetModel 新增或覆盖一个模型别名。
func (c *Config) SetModel(alias string, m Model) error {
	if err := validateAlias(alias); err != nil {
		return err
	}
	if err := validateModel(m); err != nil {
		return err
	}
	c.Models[alias] = m
	return c.save()
}

// DeleteModel 删除一个模型别名。默认模型指向的别名不能删。
func (c *Config) DeleteModel(alias string) error {
	if _, ok := c.Models[alias]; !ok {
		return fmt.Errorf("模型 %q 不存在", alias)
	}
	if alias == c.DefaultModel {
		return fmt.Errorf("%q 是当前默认模型，请先把默认模型改成其他别名", alias)
	}
	delete(c.Models, alias)
	return c.save()
}

// SetDefaultModel 修改默认模型指向的别名，不改别名本身的内容。
func (c *Config) SetDefaultModel(alias string) error {
	if _, ok := c.Models[alias]; !ok {
		return fmt.Errorf("模型 %q 不存在：可用 %s", alias, strings.Join(c.ModelNames(), "、"))
	}
	c.DefaultModel = alias
	return c.save()
}

// KeySource 返回某个接口的密钥来源：env、config 或空（未配置）。不返回明文。
func (c *Config) KeySource(provider string) string {
	p, ok := ProviderByID(provider)
	if !ok {
		return ""
	}
	if strings.TrimSpace(os.Getenv(p.KeyEnv)) != "" {
		return "env"
	}
	if strings.TrimSpace(c.Keys[provider]) != "" {
		return "config"
	}
	return ""
}

// Key 返回某个接口的密钥，优先固定环境变量，其次 config.json 的 keys。
func (c *Config) Key(provider string) (string, error) {
	p, ok := ProviderByID(provider)
	if !ok {
		return "", fmt.Errorf("未知的 provider %q：内置支持 %s", provider, strings.Join(providerIDs(), "、"))
	}
	if key := strings.TrimSpace(os.Getenv(p.KeyEnv)); key != "" {
		return key, nil
	}
	if key := strings.TrimSpace(c.Keys[provider]); key != "" {
		return key, nil
	}
	return "", fmt.Errorf("未配置 %s 的 API key：请设置环境变量 %s，或执行 treeagent key set %s",
		provider, p.KeyEnv, provider)
}

// SetKey 设置或删除某个接口在 config.json 里的密钥。key 为空表示删除。
func (c *Config) SetKey(provider, key string) error {
	if _, ok := ProviderByID(provider); !ok {
		return fmt.Errorf("未知的 provider %q：内置支持 %s", provider, strings.Join(providerIDs(), "、"))
	}
	if c.Keys == nil {
		c.Keys = map[string]string{}
	}
	if key = strings.TrimSpace(key); key == "" {
		delete(c.Keys, provider)
	} else {
		c.Keys[provider] = key
	}
	return c.save()
}

// Target 返回接口地址和解析后的密钥，供 llm.Router 使用。
func (c *Config) Target(provider string) (baseURL, apiKey string, err error) {
	p, ok := ProviderByID(provider)
	if !ok {
		return "", "", fmt.Errorf("未知的 provider %q：内置支持 %s", provider, strings.Join(providerIDs(), "、"))
	}
	key, err := c.Key(provider)
	if err != nil {
		return "", "", err
	}
	return p.BaseURL, key, nil
}
