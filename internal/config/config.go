package config

import (
	"cc-proxy/internal/ccp"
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
	var data []byte
	var err error

	// 1) ~/.ccp/config.json
	ccpConfig := ccp.ConfigFile()
	data, err = os.ReadFile(ccpConfig)

	// 2) Fallback: source dir providers.json (via runtime.Caller)
	if err != nil {
		_, filename, _, _ := runtime.Caller(0)
		root := filepath.Join(filepath.Dir(filename), "..", "..")
		path := filepath.Join(root, "providers.json")
		data, err = os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("config not found at %s or %s", ccpConfig, path)
		}
	}

	var providers []ProviderConfig
	if err := json.Unmarshal(data, &providers); err != nil {
		return nil, fmt.Errorf("config parse: %w", err)
	}

	port := 9099
	if v := os.Getenv("CC_PROXY_PORT"); v != "" {
		fmt.Sscanf(v, "%d", &port)
	}

	return &Config{Port: port, Providers: providers}, nil
}
