package provider

import (
	"bufio"
	"bytes"
	"cc-proxy/internal/config"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	geminiCacheBase = "https://generativelanguage.googleapis.com/v1beta/cachedContents"
	cacheMinChars   = 50000
	cacheTTL        = 3600 // seconds
)

// ─── Context Cache ────────────────────────────────────────────────────────────

type cacheEntry struct {
	name      string
	expiresAt time.Time
}

type ctxCache struct {
	mu      sync.Mutex
	entries map[string]cacheEntry
}

func newCtxCache() *ctxCache { return &ctxCache{entries: make(map[string]cacheEntry)} }

func (c *ctxCache) get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || time.Now().After(e.expiresAt.Add(-5*time.Minute)) {
		delete(c.entries, key)
		return "", false
	}
	return e.name, true
}

func (c *ctxCache) set(key, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = cacheEntry{name: name, expiresAt: time.Now().Add(cacheTTL * time.Second)}
}

func (c *ctxCache) invalidate(cacheName string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range c.entries {
		if v.name == cacheName {
			delete(c.entries, k)
		}
	}
}

func (c *ctxCache) evict() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for k, v := range c.entries {
		if now.After(v.expiresAt) {
			delete(c.entries, k)
		}
	}
}

// ─── GeminiProvider ───────────────────────────────────────────────────────────

type GeminiProvider struct {
	name     string
	baseURL  string
	apiKey   string
	models   []string
	cache    *ctxCache
	sigMu    sync.RWMutex
	sigCache map[string]string // tool_id → thoughtSignature
}

func init() {
	Register("gemini", func(pc config.ProviderConfig, apiKey string) Provider {
		return NewGemini(pc.Name, pc.BaseURL, apiKey, pc.Models)
	})
}

func NewGemini(name, baseURL, apiKey string, models []string) *GeminiProvider {
	return &GeminiProvider{
		name:     name,
		baseURL:  baseURL,
		apiKey:   apiKey,
		models:   models,
		cache:    newCtxCache(),
		sigCache: make(map[string]string),
	}
}

func (g *GeminiProvider) Name() string     { return g.name }
func (g *GeminiProvider) Models() []string { return g.models }

func (g *GeminiProvider) Handle(w http.ResponseWriter, r *http.Request, rawBody []byte) error {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &body); err != nil {
		return fmt.Errorf("gemini: parse body: %w", err)
	}

	var isStream bool
	if s, ok := body["stream"]; ok {
		json.Unmarshal(s, &isStream)
	}

	var claudeModel string
	if m, ok := body["model"]; ok {
		json.Unmarshal(m, &claudeModel)
	}

	geminiModel := g.resolveModel(claudeModel)
	geminiBody, cacheName := g.buildRequest(body, geminiModel)

	if isStream {
		return g.handleStream(w, r, geminiModel, geminiBody, rawBody, claudeModel, cacheName)
	}
	return g.handleNonStream(w, r, geminiModel, geminiBody, rawBody, claudeModel, cacheName)
}

func (g *GeminiProvider) resolveModel(m string) string {
	if m == "" {
		m = g.models[0]
	}
	if !strings.HasPrefix(m, "models/") {
		m = "models/" + m
	}
	return m
}

// ─── Request building ─────────────────────────────────────────────────────────

var unsupportedSchemaKeys = map[string]bool{
	"$schema": true, "additionalProperties": true, "$id": true,
	"default": true, "examples": true,
	"propertyNames": true, "const": true,
	"exclusiveMinimum": true, "exclusiveMaximum": true,
}

func cleanSchema(v interface{}) interface{} {
	switch val := v.(type) {
	case map[string]interface{}:
		out := make(map[string]interface{})
		typ, _ := val["type"].(string)
		for k, child := range val {
			if unsupportedSchemaKeys[k] {
				continue
			}
			if k == "format" && typ == "string" {
				if s, ok := child.(string); ok && s != "enum" && s != "date-time" {
					continue
				}
			}
			out[k] = cleanSchema(child)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(val))
		for i, item := range val {
			out[i] = cleanSchema(item)
		}
		return out
	default:
		return v
	}
}

func (g *GeminiProvider) buildSystemInstruction(body map[string]json.RawMessage) map[string]interface{} {
	text := ""
	if sys, ok := body["system"]; ok {
		var s string
		if err := json.Unmarshal(sys, &s); err == nil {
			text = s
		} else {
			var blocks []map[string]interface{}
			if err := json.Unmarshal(sys, &blocks); err == nil {
				var parts []string
				for _, b := range blocks {
					if b["type"] == "text" {
						if t, ok := b["text"].(string); ok {
							parts = append(parts, t)
						}
					}
				}
				text = strings.Join(parts, " ")
			}
		}
	}
	combined := strings.TrimSpace(text + "\n\n" + SystemInjection)
	return map[string]interface{}{"parts": []map[string]interface{}{{"text": combined}}}
}

func (g *GeminiProvider) buildTools(body map[string]json.RawMessage) []interface{} {
	toolsRaw, ok := body["tools"]
	if !ok {
		return nil
	}
	var tools []map[string]interface{}
	if err := json.Unmarshal(toolsRaw, &tools); err != nil {
		return nil
	}
	var decls []map[string]interface{}
	for _, t := range tools {
		schema := t["input_schema"]
		if schema != nil {
			var s interface{}
			b, _ := json.Marshal(schema)
			json.Unmarshal(b, &s)
			schema = cleanSchema(s)
		}
		desc, _ := t["description"].(string)
		decls = append(decls, map[string]interface{}{
			"name":        t["name"],
			"description": desc,
			"parameters":  schema,
		})
	}
	return []interface{}{map[string]interface{}{"functionDeclarations": decls}}
}

func (g *GeminiProvider) buildGenConfig(body map[string]json.RawMessage) map[string]interface{} {
	cfg := map[string]interface{}{}
	if v, ok := body["max_tokens"]; ok {
		var n int
		if json.Unmarshal(v, &n) == nil {
			cfg["maxOutputTokens"] = n
		}
	}
	if v, ok := body["temperature"]; ok {
		var f float64
		if json.Unmarshal(v, &f) == nil {
			cfg["temperature"] = f
		}
	}
	if v, ok := body["top_p"]; ok {
		var f float64
		if json.Unmarshal(v, &f) == nil {
			cfg["topP"] = f
		}
	}
	return cfg
}

func (g *GeminiProvider) contentToGeminiParts(content json.RawMessage) []map[string]interface{} {
	// string form
	var s string
	if err := json.Unmarshal(content, &s); err == nil {
		return []map[string]interface{}{{"text": s}}
	}
	// block list
	var blocks []map[string]interface{}
	if err := json.Unmarshal(content, &blocks); err != nil {
		return nil
	}
	var parts []map[string]interface{}
	for _, b := range blocks {
		btype, _ := b["type"].(string)
		switch btype {
		case "text":
			parts = append(parts, map[string]interface{}{"text": b["text"]})
		case "image":
			src, _ := b["source"].(map[string]interface{})
			if src["type"] == "base64" {
				parts = append(parts, map[string]interface{}{
					"inlineData": map[string]interface{}{
						"mimeType": firstStr(src["mediaType"], src["media_type"], "image/png"),
						"data":     src["data"],
					},
				})
			} else if src["type"] == "url" {
				parts = append(parts, map[string]interface{}{"fileData": map[string]interface{}{"fileUri": src["url"]}})
			}
		case "tool_use":
			toolID, _ := b["id"].(string)
			fc := map[string]interface{}{"name": b["name"], "args": b["input"]}
			part := map[string]interface{}{"functionCall": fc}
			g.sigMu.RLock()
			if sig, ok := g.sigCache[toolID]; ok {
				part["thoughtSignature"] = sig
			}
			g.sigMu.RUnlock()
			parts = append(parts, part)
		case "tool_result":
			raw := b["content"]
			var text string
			switch v := raw.(type) {
			case string:
				text = v
			case []interface{}:
				var lines []string
				for _, item := range v {
					if m, ok := item.(map[string]interface{}); ok && m["type"] == "text" {
						lines = append(lines, fmt.Sprintf("%v", m["text"]))
					}
				}
				text = strings.Join(lines, "\n")
			}
			if text == "" {
				text = "No content"
			}
			toolID, _ := b["tool_use_id"].(string)
			parts = append(parts, map[string]interface{}{
				"functionResponse": map[string]interface{}{
					"name":     toolID,
					"response": map[string]interface{}{"output": text},
				},
			})
		case "thinking":
			// drop
		}
	}
	return parts
}

func firstStr(vals ...interface{}) string {
	for _, v := range vals {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func (g *GeminiProvider) msgsToGeminiContents(messages []map[string]json.RawMessage) []map[string]interface{} {
	var out []map[string]interface{}
	for _, msg := range messages {
		var role string
		json.Unmarshal(msg["role"], &role)
		if role == "assistant" {
			role = "model"
		} else {
			role = "user"
		}
		parts := g.contentToGeminiParts(msg["content"])
		if len(parts) > 0 {
			out = append(out, map[string]interface{}{"role": role, "parts": parts})
		}
	}
	return out
}

func findCacheSplit(messages []map[string]json.RawMessage) int {
	if len(messages) < 2 {
		return 0
	}
	for i := len(messages) - 1; i >= 0; i-- {
		var blocks []map[string]interface{}
		if err := json.Unmarshal(messages[i]["content"], &blocks); err == nil {
			for _, b := range blocks {
				if _, ok := b["cache_control"]; ok {
					return i
				}
			}
		}
	}
	return len(messages) - 1
}

func cacheKey(model string, system, contents interface{}) string {
	b, _ := json.Marshal(map[string]interface{}{"m": model, "s": system, "c": contents})
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func totalChars(contents []map[string]interface{}) int {
	b, _ := json.Marshal(contents)
	return len(b)
}

func (g *GeminiProvider) getOrCreateCache(model string, system map[string]interface{}, contents []map[string]interface{}) string {
	if totalChars(contents) < cacheMinChars {
		return ""
	}
	g.cache.evict()
	key := cacheKey(model, system, contents)
	if name, ok := g.cache.get(key); ok {
		log.Printf("ctx_cache hit: %s", name)
		return name
	}
	name := g.createCache(model, system, contents)
	if name != "" {
		g.cache.set(key, name)
	}
	return name
}

func (g *GeminiProvider) createCache(model string, system map[string]interface{}, contents []map[string]interface{}) string {
	modelID := model
	if !strings.HasPrefix(modelID, "models/") {
		modelID = "models/" + modelID
	}
	payload := map[string]interface{}{
		"model":             modelID,
		"contents":          contents,
		"ttl":               fmt.Sprintf("%ds", cacheTTL),
		"systemInstruction": system,
	}
	b, _ := json.Marshal(payload)
	url := fmt.Sprintf("%s?key=%s", geminiCacheBase, g.apiKey)
	resp, err := http.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		log.Printf("ctx_cache create error: %v", err)
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		log.Printf("ctx_cache create failed %d: %.300s", resp.StatusCode, body)
		return ""
	}
	var result map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&result)
	name, _ := result["name"].(string)
	log.Printf("ctx_cache created: %s  turns=%d  ~%d chars", name, len(contents), totalChars(contents))
	return name
}

func (g *GeminiProvider) buildRequest(body map[string]json.RawMessage, geminiModel string) (map[string]interface{}, string) {
	systemInstruction := g.buildSystemInstruction(body)
	tools := g.buildTools(body)
	genConfig := g.buildGenConfig(body)

	var rawMessages []json.RawMessage
	if m, ok := body["messages"]; ok {
		json.Unmarshal(m, &rawMessages)
	}
	messages := make([]map[string]json.RawMessage, len(rawMessages))
	for i, rm := range rawMessages {
		json.Unmarshal(rm, &messages[i])
	}

	var cacheName string
	split := findCacheSplit(messages)
	if split > 0 {
		cachedContents := g.msgsToGeminiContents(messages[:split])
		if len(cachedContents) > 0 {
			cacheName = g.getOrCreateCache(geminiModel, systemInstruction, cachedContents)
		}
	}

	geminiBody := map[string]interface{}{}
	if cacheName != "" {
		geminiBody["cachedContent"] = cacheName
		geminiBody["contents"] = g.msgsToGeminiContents(messages[split:])
		log.Printf("Using ctx_cache %s  fresh_msgs=%d", cacheName, len(messages[split:]))
	} else {
		geminiBody["contents"] = g.msgsToGeminiContents(messages)
		geminiBody["systemInstruction"] = systemInstruction
	}
	if tools != nil {
		geminiBody["tools"] = tools
	}
	if len(genConfig) > 0 {
		geminiBody["generationConfig"] = genConfig
	}
	return geminiBody, cacheName
}

// ─── Streaming ────────────────────────────────────────────────────────────────

var finishMap = map[string]string{
	"STOP":       "end_turn",
	"MAX_TOKENS": "max_tokens",
	"SAFETY":     "stop_sequence",
	"RECITATION": "stop_sequence",
	"OTHER":      "stop_sequence",
}

func sse(event string, data interface{}) []byte {
	b, _ := json.Marshal(data)
	return []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", event, b))
}

func (g *GeminiProvider) handleStream(w http.ResponseWriter, r *http.Request, model string, geminiBody map[string]interface{}, rawBody []byte, claudeModel, cacheName string) error {
	url := fmt.Sprintf("%s/%s:streamGenerateContent?key=%s&alt=sse", g.baseURL, model, g.apiKey)

	retry := func(body map[string]interface{}) (*http.Response, error) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		return http.DefaultClient.Do(req)
	}

	resp, err := retry(geminiBody)
	if err != nil {
		return err
	}

	if resp.StatusCode == 400 || resp.StatusCode == 404 {
		if cacheName != "" {
			resp.Body.Close()
			log.Printf("ctx_cache error %d, retrying without cache", resp.StatusCode)
			g.cache.invalidate(cacheName)
			geminiBody, _ = g.buildRequestNocache(rawBody, model)
			resp, err = retry(geminiBody)
			if err != nil {
				return err
			}
		}
	}
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		http.Error(w, string(body), resp.StatusCode)
		return nil
	}
	defer resp.Body.Close()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher, _ := w.(http.Flusher)

	reqID := fmt.Sprintf("msg_%x", sha256.Sum256([]byte(time.Now().String())))[:28]
	w.Write(sse("message_start", map[string]interface{}{
		"type": "message_start",
		"message": map[string]interface{}{
			"id": reqID, "type": "message", "role": "assistant",
			"content": []interface{}{}, "model": claudeModel,
			"stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]int{"input_tokens": 0, "output_tokens": 0},
		},
	}))
	w.Write(sse("content_block_start", map[string]interface{}{
		"type": "content_block_start", "index": 0,
		"content_block": map[string]interface{}{"type": "text", "text": ""},
	}))
	w.Write(sse("ping", map[string]interface{}{"type": "ping"}))
	if flusher != nil {
		flusher.Flush()
	}

	inputTokens, outputTokens, cacheReadTokens := 0, 0, 0
	stopReason := "end_turn"
	textBlockOpen := true
	toolIndex := 1

	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		raw := strings.TrimSpace(line[5:])
		if raw == "" {
			continue
		}
		var chunk map[string]interface{}
		if err := json.Unmarshal([]byte(raw), &chunk); err != nil {
			continue
		}

		candidates, _ := chunk["candidates"].([]interface{})
		candidate := map[string]interface{}{}
		if len(candidates) > 0 {
			candidate, _ = candidates[0].(map[string]interface{})
		}
		parts := []interface{}{}
		if content, ok := candidate["content"].(map[string]interface{}); ok {
			if p, ok := content["parts"].([]interface{}); ok {
				parts = p
			}
		}
		if usage, ok := chunk["usageMetadata"].(map[string]interface{}); ok {
			if v, ok := usage["promptTokenCount"].(float64); ok {
				inputTokens = int(v)
			}
			if v, ok := usage["candidatesTokenCount"].(float64); ok {
				outputTokens = int(v)
			}
			if v, ok := usage["cachedContentTokenCount"].(float64); ok {
				cacheReadTokens = int(v)
			}
		}
		if finish, ok := candidate["finishReason"].(string); ok && finish != "" {
			if mapped, ok := finishMap[finish]; ok {
				stopReason = mapped
			}
		}

		for _, p := range parts {
			part, _ := p.(map[string]interface{})
			if part["thought"] == true {
				continue
			}
			if fc, ok := part["functionCall"].(map[string]interface{}); ok {
				if textBlockOpen {
					w.Write(sse("content_block_stop", map[string]interface{}{"type": "content_block_stop", "index": 0}))
					textBlockOpen = false
				}
				toolID := fmt.Sprintf("toolu_%x", sha256.Sum256([]byte(fmt.Sprintf("%d%v", toolIndex, time.Now()))))[:28]
				if sig, ok := part["thoughtSignature"].(string); ok && sig != "" {
					g.sigMu.Lock()
					g.sigCache[toolID] = sig
					g.sigMu.Unlock()
				}
				args := fc["args"]
				if args == nil {
					args = map[string]interface{}{}
				}
				argsJSON, _ := json.Marshal(args)
				w.Write(sse("content_block_start", map[string]interface{}{
					"type": "content_block_start", "index": toolIndex,
					"content_block": map[string]interface{}{
						"type": "tool_use", "id": toolID, "name": fc["name"], "input": map[string]interface{}{},
					},
				}))
				w.Write(sse("content_block_delta", map[string]interface{}{
					"type": "content_block_delta", "index": toolIndex,
					"delta": map[string]interface{}{"type": "input_json_delta", "partial_json": string(argsJSON)},
				}))
				w.Write(sse("content_block_stop", map[string]interface{}{"type": "content_block_stop", "index": toolIndex}))
				toolIndex++
			} else if text, ok := part["text"].(string); ok && text != "" {
				w.Write(sse("content_block_delta", map[string]interface{}{
					"type": "content_block_delta", "index": 0,
					"delta": map[string]interface{}{"type": "text_delta", "text": text},
				}))
			}
		}
		if flusher != nil {
			flusher.Flush()
		}
	}

	if textBlockOpen {
		w.Write(sse("content_block_stop", map[string]interface{}{"type": "content_block_stop", "index": 0}))
	}
	w.Write(sse("message_delta", map[string]interface{}{
		"type":  "message_delta",
		"delta": map[string]interface{}{"stop_reason": stopReason, "stop_sequence": nil},
		"usage": map[string]interface{}{
			"output_tokens":           outputTokens,
			"cache_read_input_tokens": cacheReadTokens,
		},
	}))
	if cacheReadTokens > 0 {
		log.Printf("cache savings: %d/%d tokens cached (%.0f%%)",
			cacheReadTokens, inputTokens, 100*float64(cacheReadTokens)/float64(max(inputTokens, 1)))
	}
	w.Write(sse("message_stop", map[string]interface{}{"type": "message_stop"}))
	if flusher != nil {
		flusher.Flush()
	}
	return nil
}

// ─── Non-streaming ────────────────────────────────────────────────────────────

func (g *GeminiProvider) handleNonStream(w http.ResponseWriter, r *http.Request, model string, geminiBody map[string]interface{}, rawBody []byte, claudeModel, cacheName string) error {
	url := fmt.Sprintf("%s/%s:generateContent?key=%s", g.baseURL, model, g.apiKey)

	doPost := func(body map[string]interface{}) (*http.Response, error) {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		return http.DefaultClient.Do(req)
	}

	resp, err := doPost(geminiBody)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if (resp.StatusCode == 400 || resp.StatusCode == 404) && cacheName != "" {
		log.Printf("ctx_cache error %d, retrying without cache", resp.StatusCode)
		g.cache.invalidate(cacheName)
		geminiBody, _ = g.buildRequestNocache(rawBody, model)
		resp2, err2 := doPost(geminiBody)
		if err2 != nil {
			return err2
		}
		defer resp2.Body.Close()
		return g.writeNonStreamResponse(w, resp2, claudeModel)
	}
	return g.writeNonStreamResponse(w, resp, claudeModel)
}

func (g *GeminiProvider) writeNonStreamResponse(w http.ResponseWriter, resp *http.Response, claudeModel string) error {
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		log.Printf("Gemini error %d: %s", resp.StatusCode, body)
		http.Error(w, string(body), resp.StatusCode)
		return nil
	}

	var geminiResp map[string]interface{}
	if err := json.Unmarshal(body, &geminiResp); err != nil {
		return err
	}

	reqID := fmt.Sprintf("msg_%x", sha256.Sum256(body))[:28]
	candidates, _ := geminiResp["candidates"].([]interface{})
	candidate := map[string]interface{}{}
	if len(candidates) > 0 {
		candidate, _ = candidates[0].(map[string]interface{})
	}
	parts := []interface{}{}
	if content, ok := candidate["content"].(map[string]interface{}); ok {
		if p, ok := content["parts"].([]interface{}); ok {
			parts = p
		}
	}
	usage, _ := geminiResp["usageMetadata"].(map[string]interface{})
	finish, _ := candidate["finishReason"].(string)
	stopReason := finishMap[finish]
	if stopReason == "" {
		stopReason = "end_turn"
	}

	var contentBlocks []map[string]interface{}
	for _, p := range parts {
		part, _ := p.(map[string]interface{})
		if part["thought"] == true {
			continue
		}
		if text, ok := part["text"].(string); ok {
			contentBlocks = append(contentBlocks, map[string]interface{}{"type": "text", "text": text})
		} else if fc, ok := part["functionCall"].(map[string]interface{}); ok {
			toolID := fmt.Sprintf("toolu_%x", sha256.Sum256([]byte(fmt.Sprintf("%v", fc))))[:28]
			if sig, ok := part["thoughtSignature"].(string); ok && sig != "" {
				g.sigMu.Lock()
				g.sigCache[toolID] = sig
				g.sigMu.Unlock()
			}
			contentBlocks = append(contentBlocks, map[string]interface{}{
				"type":  "tool_use",
				"id":    toolID,
				"name":  fc["name"],
				"input": fc["args"],
			})
		}
	}

	getInt := func(m map[string]interface{}, k string) int {
		if v, ok := m[k].(float64); ok {
			return int(v)
		}
		return 0
	}

	out := map[string]interface{}{
		"id":            reqID,
		"type":          "message",
		"role":          "assistant",
		"content":       contentBlocks,
		"model":         claudeModel,
		"stop_reason":   stopReason,
		"stop_sequence": nil,
		"usage": map[string]interface{}{
			"input_tokens":                getInt(usage, "promptTokenCount"),
			"output_tokens":               getInt(usage, "candidatesTokenCount"),
			"cache_read_input_tokens":     getInt(usage, "cachedContentTokenCount"),
			"cache_creation_input_tokens": 0,
		},
	}

	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(out)
}

func (g *GeminiProvider) buildRequestNocache(rawBody []byte, model string) (map[string]interface{}, string) {
	var body map[string]json.RawMessage
	json.Unmarshal(rawBody, &body)
	systemInstruction := g.buildSystemInstruction(body)
	tools := g.buildTools(body)
	genConfig := g.buildGenConfig(body)

	var rawMessages []json.RawMessage
	if m, ok := body["messages"]; ok {
		json.Unmarshal(m, &rawMessages)
	}
	messages := make([]map[string]json.RawMessage, len(rawMessages))
	for i, rm := range rawMessages {
		json.Unmarshal(rm, &messages[i])
	}

	geminiBody := map[string]interface{}{
		"contents":          g.msgsToGeminiContents(messages),
		"systemInstruction": systemInstruction,
	}
	if tools != nil {
		geminiBody["tools"] = tools
	}
	if len(genConfig) > 0 {
		geminiBody["generationConfig"] = genConfig
	}
	return geminiBody, ""
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
