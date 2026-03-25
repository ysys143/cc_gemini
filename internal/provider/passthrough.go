package provider

import (
	"bytes"
	"cc-proxy/internal/config"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// PassthroughProvider forwards requests to an Anthropic-compatible API endpoint.
// authScheme: "bearer" (default) or "x-api-key" (for native Anthropic API).
// forwardAuth: forward original auth headers from the incoming request (e.g. Max subscription).
type PassthroughProvider struct {
	name        string
	baseURL     string
	apiKey      string
	models      []string
	authScheme  string // "bearer" | "x-api-key"
	skipInject  bool   // skip SystemInjection (e.g. native Anthropic)
	forwardAuth bool   // pass through original Authorization/x-api-key headers as-is
}

func init() {
	Register("passthrough", func(pc config.ProviderConfig, apiKey string) Provider {
		return NewPassthrough(pc.Name, pc.BaseURL, apiKey, pc.Models)
	})
	Register("anthropic", func(pc config.ProviderConfig, _ string) Provider {
		return NewPassthroughForwardAuth(pc.Name, pc.BaseURL, pc.Models)
	})
}

func NewPassthrough(name, baseURL, apiKey string, models []string) *PassthroughProvider {
	return &PassthroughProvider{name: name, baseURL: baseURL, apiKey: apiKey, models: models, authScheme: "bearer"}
}

func NewPassthroughXAPIKey(name, baseURL, apiKey string, models []string) *PassthroughProvider {
	return &PassthroughProvider{name: name, baseURL: baseURL, apiKey: apiKey, models: models, authScheme: "x-api-key", skipInject: true}
}

func NewPassthroughForwardAuth(name, baseURL string, models []string) *PassthroughProvider {
	return &PassthroughProvider{name: name, baseURL: baseURL, models: models, authScheme: "x-api-key", skipInject: true, forwardAuth: true}
}

func (p *PassthroughProvider) Name() string     { return p.name }
func (p *PassthroughProvider) Models() []string { return p.models }

func (p *PassthroughProvider) Handle(w http.ResponseWriter, r *http.Request, body []byte) error {
	if !p.skipInject {
		body = injectSystemPrompt(body)
	}

	target := strings.TrimRight(p.baseURL, "/") + "/v1/messages"
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("passthrough build request: %w", err)
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	if p.forwardAuth {
		// Forward original auth headers from Claude Code (e.g. Max subscription bearer token)
		for _, h := range []string{"Authorization", "x-api-key", "anthropic-beta"} {
			if v := r.Header.Get(h); v != "" {
				req.Header.Set(h, v)
			}
		}
	} else {
		if p.authScheme == "x-api-key" {
			req.Header.Set("x-api-key", p.apiKey)
		} else {
			req.Header.Set("Authorization", "Bearer "+p.apiKey)
		}
		if v := r.Header.Get("anthropic-beta"); v != "" {
			req.Header.Set("anthropic-beta", v)
		}
	}

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("passthrough do request: %w", err)
	}
	defer resp.Body.Close()

	// Copy response headers
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)

	// Stream bytes directly
	if _, err := io.Copy(w, resp.Body); err != nil {
		return fmt.Errorf("passthrough stream: %w", err)
	}
	return nil
}

// injectSystemPrompt appends SystemInjection to the body's system field.
func injectSystemPrompt(body []byte) []byte {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		return body
	}

	existing := ""
	if sys, ok := m["system"]; ok {
		// system can be string or array of content blocks
		var s string
		if err := json.Unmarshal(sys, &s); err == nil {
			existing = s
		} else {
			// array form: extract text blocks
			var blocks []map[string]json.RawMessage
			if err := json.Unmarshal(sys, &blocks); err == nil {
				var parts []string
				for _, b := range blocks {
					if t, ok := b["text"]; ok {
						var txt string
						if err := json.Unmarshal(t, &txt); err == nil {
							parts = append(parts, txt)
						}
					}
				}
				existing = strings.Join(parts, " ")
			}
		}
	}

	combined := strings.TrimSpace(existing+"\n\n"+SystemInjection)
	injected, err := json.Marshal(combined)
	if err != nil {
		return body
	}
	m["system"] = injected

	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}
