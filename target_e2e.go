//go:build e2e

package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/treemakerli/TreeAgent/internal/config"
)

// E2E 构建只接受本机端口。配置错误时不能回退到真实接口或密钥。
func modelTarget(_ *config.Config, provider string) (string, string, error) {
	if provider != "deepseek" {
		return "", "", fmt.Errorf("unexpected E2E provider %q", provider)
	}
	port, err := strconv.ParseUint(os.Getenv("TREEAGENT_E2E_PORT"), 10, 16)
	if err != nil || port == 0 {
		return "", "", errors.New("invalid TREEAGENT_E2E_PORT")
	}
	return fmt.Sprintf("http://127.0.0.1:%d", port), "e2e-only", nil
}
