// Package config 负责加载模型接口配置。密钥只来自环境变量或仓库之外的文件。
package config

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const (
	EnvAPIKey  = "TREEAGENT_API_KEY"
	EnvBaseURL = "TREEAGENT_BASE_URL"
	EnvModel   = "TREEAGENT_MODEL"
)

type Config struct {
	APIKey  string
	BaseURL string
	Model   string
}

// Home 是 TreeAgent 的数据目录，默认 ~/.treeagent。
func Home() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".treeagent"), nil
}

// Load 读取配置，优先级：环境变量 > 配置文件。
// 文件里的值不会写回进程环境，避免被 bash 工具的子进程继承。
func Load(path string) (Config, error) {
	values, err := parseFile(path)
	if err != nil {
		return Config{}, err
	}
	get := func(key string) string {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
		return values[key]
	}
	cfg := Config{
		APIKey:  get(EnvAPIKey),
		BaseURL: strings.TrimRight(get(EnvBaseURL), "/"),
		Model:   get(EnvModel),
	}

	var missing []string
	for _, item := range []struct{ key, value string }{
		{EnvAPIKey, cfg.APIKey}, {EnvBaseURL, cfg.BaseURL}, {EnvModel, cfg.Model},
	} {
		if item.value == "" {
			missing = append(missing, item.key)
		}
	}
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("缺少配置 %s：请设置环境变量，或写入 %s", strings.Join(missing, ", "), path)
	}
	return cfg, nil
}

func parseFile(path string) (map[string]string, error) {
	values := map[string]string{}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return values, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s 含密钥但其他用户可访问，请执行 chmod 600 %s", path, path)
	}

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), "\"'")
	}
	return values, scanner.Err()
}
