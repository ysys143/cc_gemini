package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

type ProviderConfig struct {
	Name      string            `json:"name"`
	Type      string            `json:"type"`
	BaseURL   string            `json:"base_url"`
	APIKeyEnv string            `json:"api_key_env"`
	AuthFile  string            `json:"auth_file"`
	Models    []string          `json:"models"`
	Flags     map[string]string `json:"flags"` // short flag → model name
}

type Config struct {
	Port      int
	Providers []ProviderConfig
}

func Load() (*Config, error) {
	// providers.json: same dir as this file's module root
	_, filename, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(filename), "..", "..")
	path := filepath.Join(root, "providers.json")

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("providers.json: %w", err)
	}

	var providers []ProviderConfig
	if err := json.Unmarshal(data, &providers); err != nil {
		return nil, fmt.Errorf("providers.json parse: %w", err)
	}

	port := 9099
	if v := os.Getenv("CC_PROXY_PORT"); v != "" {
		fmt.Sscanf(v, "%d", &port)
	}

	return &Config{Port: port, Providers: providers}, nil
}
