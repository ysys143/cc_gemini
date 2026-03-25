package scrub

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"sync"
)

// Registry maps real secret values ↔ placeholder tokens.
// Scrub replaces secrets with placeholders before forwarding to the model.
// Restore replaces placeholders back with secrets in the response.
type Registry struct {
	mu      sync.RWMutex
	forward map[string]string // secret → {{NAME}}
	reverse map[string]string // {{NAME}} → secret
}

var Global = &Registry{
	forward: make(map[string]string),
	reverse: make(map[string]string),
}

// secretSuffixes are env var name suffixes that indicate a secret value.
var secretSuffixes = []string{
	"_API_KEY", "_KEY", "_TOKEN", "_SECRET", "_PASSWORD", "_CREDENTIAL", "_CREDENTIALS",
}

// Register adds a named secret. Skips empty or very short values (< 8 chars)
// to avoid false-positive replacements on things like "sk" or "key".
func (r *Registry) Register(name, value string) {
	if len(value) < 8 {
		return
	}
	placeholder := "{{" + name + "}}"
	r.mu.Lock()
	defer r.mu.Unlock()
	r.forward[value] = placeholder
	r.reverse[placeholder] = value
}

// RegisterEnv reads the env var and registers its value under that name.
func (r *Registry) RegisterEnv(envVar string) {
	if v := os.Getenv(envVar); v != "" {
		r.Register(envVar, v)
	}
}

// RegisterAllFromEnv scans all environment variables and registers those whose
// names end with a known secret suffix (e.g. _KEY, _TOKEN, _SECRET).
// Values shorter than 16 chars are skipped to reduce false positives.
// Additional env var names can be added via CC_PROXY_SCRUB_ENVS (comma-separated).
// Returns the number of newly registered secrets.
func (r *Registry) RegisterAllFromEnv() int {
	// Extra names requested by the user
	extras := map[string]bool{}
	for _, name := range strings.Split(os.Getenv("CC_PROXY_SCRUB_ENVS"), ",") {
		name = strings.TrimSpace(name)
		if name != "" {
			extras[name] = true
		}
	}

	count := 0
	before := r.Len()
	for _, kv := range os.Environ() {
		idx := strings.IndexByte(kv, '=')
		if idx < 0 {
			continue
		}
		name, value := kv[:idx], kv[idx+1:]
		if len(value) < 16 {
			continue
		}
		nameUpper := strings.ToUpper(name)
		matched := extras[name]
		if !matched {
			for _, suffix := range secretSuffixes {
				if strings.HasSuffix(nameUpper, suffix) {
					matched = true
					break
				}
			}
		}
		if matched {
			r.Register(name, value)
		}
	}
	count = r.Len() - before
	return count
}

// RegisterFromFile reads a JSON file at path and registers any string values
// found at any depth whose length is at least 32 chars.
// The name prefix is used to build placeholder names (e.g. "openai_auth").
func (r *Registry) RegisterFromFile(namePrefix, path string) error {
	// Expand ~ to home directory
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path = home + path[1:]
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var raw interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	n := 0
	extractStrings(raw, namePrefix, &n, r)
	return nil
}

// extractStrings recursively walks a JSON-decoded value and registers strings.
func extractStrings(v interface{}, prefix string, n *int, r *Registry) {
	switch t := v.(type) {
	case string:
		if len(t) >= 32 {
			*n++
			r.Register(prefix+"_"+strings.ToUpper(prefix)+"_"+string(rune('0'+*n)), t)
		}
	case map[string]interface{}:
		for k, child := range t {
			extractStrings(child, prefix+"_"+k, n, r)
		}
	case []interface{}:
		for i, child := range t {
			extractStrings(child, prefix+"_"+string(rune('0'+i)), n, r)
		}
	}
}

// Scrub replaces all known secret values in data with their placeholders.
// Returns the scrubbed copy; original is unmodified.
func (r *Registry) Scrub(data []byte) []byte {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for secret, placeholder := range r.forward {
		data = bytes.ReplaceAll(data, []byte(secret), []byte(placeholder))
	}
	return data
}

// Restore replaces all placeholders in data with their real secret values.
func (r *Registry) Restore(data []byte) []byte {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for placeholder, secret := range r.reverse {
		data = bytes.ReplaceAll(data, []byte(placeholder), []byte(secret))
	}
	return data
}

// Len returns the number of registered secrets.
func (r *Registry) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.forward)
}
