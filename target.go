//go:build !e2e

package main

import "github.com/treemakerli/TreeAgent/internal/config"

func modelTarget(cfg *config.Config, provider string) (string, string, error) {
	return cfg.Target(provider)
}
