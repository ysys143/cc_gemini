package provider

import (
	"cc-proxy/internal/config"
	"fmt"
)

// FactoryFunc creates a Provider from config and a resolved API key.
// apiKey may be empty for providers that don't need one (e.g. forward-auth).
type FactoryFunc func(pc config.ProviderConfig, apiKey string) Provider

var registry = map[string]FactoryFunc{}

// Register adds a provider factory to the registry.
// Called from init() in each provider file.
func Register(typeName string, factory FactoryFunc) {
	registry[typeName] = factory
}

// Create instantiates a provider by its type name.
func Create(typeName string, pc config.ProviderConfig, apiKey string) (Provider, error) {
	factory, ok := registry[typeName]
	if !ok {
		return nil, fmt.Errorf("unknown provider type: %q", typeName)
	}
	return factory(pc, apiKey), nil
}

// RegisteredTypes returns all registered provider type names.
func RegisteredTypes() []string {
	types := make([]string, 0, len(registry))
	for t := range registry {
		types = append(types, t)
	}
	return types
}
