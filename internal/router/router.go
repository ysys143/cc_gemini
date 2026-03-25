package router

import (
	"cc-proxy/internal/ccp"
	"cc-proxy/internal/dump"
	"cc-proxy/internal/provider"
	"cc-proxy/internal/scrub"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
)

// restoreWriter intercepts response writes and restores scrubbed placeholders
// back to their real values before the data reaches the client.
type restoreWriter struct {
	http.ResponseWriter
}

func (rw *restoreWriter) Write(p []byte) (int, error) {
	return rw.ResponseWriter.Write(scrub.Global.Restore(p))
}

type Router struct {
	providers  []provider.Provider
	modelIndex map[string]provider.Provider
	defaultP   provider.Provider
	port       int
}

// fuzzyModelScore returns how well candidate matches query (higher = better, 0 = no match).
func fuzzyModelScore(candidate, query string) int {
	if strings.Contains(candidate, query) {
		return 1000 + len(query)
	}
	qParts := strings.Split(strings.ToLower(query), "-")
	cParts := strings.Split(strings.ToLower(candidate), "-")
	score := 0
	for _, q := range qParts {
		for _, c := range cParts {
			if c == q {
				score += 10
				break
			} else if strings.HasPrefix(c, q) || strings.HasPrefix(q, c) {
				score += 5
				break
			}
		}
	}
	if score < len(qParts)*5 {
		return 0
	}
	return score
}

func New(providers []provider.Provider, port int) *Router {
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
	return &Router{providers: providers, modelIndex: idx, defaultP: def, port: port}
}

func (r *Router) Register(mux *http.ServeMux) {
	mux.HandleFunc("/", r.health)
	mux.HandleFunc("/health", r.health)
	mux.HandleFunc("/v1/models", r.listModels)
	mux.HandleFunc("/v1/messages", r.messages)
}

func (r *Router) health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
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

	// Extract session ID from API key header
	sessionID := dump.ExtractSessionID(req)

	// Extract model to route
	var peek struct {
		Model string `json:"model"`
	}
	json.Unmarshal(body, &peek)

	// Per-session model override: ~/.ccp/sessions/{id}/model
	if data, err := os.ReadFile(ccp.ModelFile(sessionID)); err == nil {
		if name := strings.TrimSpace(string(data)); name != "" {
			peek.Model = name
			var m map[string]interface{}
			if json.Unmarshal(body, &m) == nil {
				m["model"] = name
				if b, err := json.Marshal(m); err == nil {
					body = b
				}
			}
		}
	}

	resolvedModel := peek.Model
	p, ok := r.modelIndex[peek.Model]
	if !ok {
		bestScore, bestKey := -1, ""
		for key := range r.modelIndex {
			score := fuzzyModelScore(key, peek.Model)
			if score > bestScore {
				bestScore, bestKey = score, key
			}
		}
		if bestScore > 0 {
			p = r.modelIndex[bestKey]
			resolvedModel = bestKey
		}
		if p == nil {
			p = r.defaultP
			resolvedModel = peek.Model
			log.Printf("unknown model %q → using default provider %s", peek.Model, p.Name())
		} else {
			log.Printf("fuzzy match %q → %q", peek.Model, resolvedModel)
			var m map[string]interface{}
			if json.Unmarshal(body, &m) == nil {
				m["model"] = resolvedModel
				if b, err := json.Marshal(m); err == nil {
					body = b
				}
			}
		}
	}

	log.Printf("→ model=%s provider=%s session=%s", resolvedModel, p.Name(), sessionID)

	// Scrub secrets from request body before forwarding to the model
	body = scrub.Global.Scrub(body)

	// Wrap ResponseWriter to restore placeholders back to real values in response
	w = &restoreWriter{ResponseWriter: w}

	// Dump capture: wrap ResponseWriter if dump is enabled
	var tw *dump.TeeResponseWriter
	var ts string
	if dump.Enabled() {
		ts = dump.SaveRequest(sessionID, body)
		tw = dump.NewTeeResponseWriter(w)
		w = tw
	}

	if err := p.Handle(w, req, body); err != nil {
		log.Printf("provider error: %v", err)
		if w.Header().Get("Content-Type") == "" {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	}

	// Dump response after provider completes
	if tw != nil {
		go dump.SaveResponse(sessionID, ts, tw)
	}
}
