package router

import (
	"cc-proxy/internal/provider"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
)

type Router struct {
	providers  []provider.Provider
	modelIndex map[string]provider.Provider
	defaultP   provider.Provider
}

func New(providers []provider.Provider) *Router {
	idx := make(map[string]provider.Provider)
	for _, p := range providers {
		for _, m := range p.Models() {
			idx[m] = p
		}
	}
	var def provider.Provider
	if len(providers) > 0 {
		def = providers[0]
	}
	return &Router{providers: providers, modelIndex: idx, defaultP: def}
}

func (r *Router) Register(mux *http.ServeMux) {
	mux.HandleFunc("/", r.health)
	mux.HandleFunc("/health", r.health)
	mux.HandleFunc("/v1/models", r.listModels)
	mux.HandleFunc("/v1/messages", r.messages)
}

func (r *Router) health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	cacheInfo := ""
	for _, p := range r.providers {
		cacheInfo += p.Name() + " "
	}
	json.NewEncoder(w).Encode(map[string]interface{}{
		"status":    "ok",
		"service":   "claude-code-proxy",
		"providers": len(r.providers),
	})
}

func (r *Router) listModels(w http.ResponseWriter, _ *http.Request) {
	var data []map[string]interface{}
	for _, p := range r.providers {
		for _, m := range p.Models() {
			data = append(data, map[string]interface{}{
				"type":         "model",
				"id":           m,
				"display_name": fmt.Sprintf("%s (%s)", m, p.Name()),
				"created_at":   "2025-01-01T00:00:00Z",
			})
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]interface{}{"data": data})
}

func (r *Router) messages(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
		return
	}

	// Extract model to route
	var peek struct {
		Model string `json:"model"`
	}
	json.Unmarshal(body, &peek)

	resolvedModel := peek.Model
	p, ok := r.modelIndex[peek.Model]
	if !ok {
		// substring 매칭: "gpt-5" → "gpt-5.4"
		for key, candidate := range r.modelIndex {
			if strings.Contains(key, peek.Model) {
				p = candidate
				resolvedModel = key
				break
			}
		}
		if p == nil {
			p = r.defaultP
			resolvedModel = peek.Model
			log.Printf("unknown model %q → using default provider %s", peek.Model, p.Name())
		} else {
			log.Printf("fuzzy match %q → %q", peek.Model, resolvedModel)
			// body의 model 필드를 실제 모델명으로 교체
			var m map[string]interface{}
			if json.Unmarshal(body, &m) == nil {
				m["model"] = resolvedModel
				if b, err := json.Marshal(m); err == nil {
					body = b
				}
			}
		}
	}

	log.Printf("→ model=%s provider=%s", resolvedModel, p.Name())
	if err := p.Handle(w, req, body); err != nil {
		log.Printf("provider error: %v", err)
		if w.Header().Get("Content-Type") == "" {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}
}
