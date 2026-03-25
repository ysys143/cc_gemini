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
	"time"
)

// OpenAIProvider translates Anthropic Messages API <-> OpenAI Chat Completions API.
type OpenAIProvider struct {
	name     string
	baseURL  string
	apiKey   string // fallback static key
	models   []string
	oauthMgr *OAuthTokenManager // non-nil when auth_file is configured
}

func init() {
	Register("openai", func(pc config.ProviderConfig, apiKey string) Provider {
		if pc.AuthFile != "" {
			return NewOpenAIWithOAuth(pc.Name, pc.BaseURL, apiKey, pc.AuthFile, pc.Models)
		}
		return NewOpenAI(pc.Name, pc.BaseURL, apiKey, pc.Models)
	})
}

func NewOpenAI(name, baseURL, apiKey string, models []string) *OpenAIProvider {
	return &OpenAIProvider{name: name, baseURL: baseURL, apiKey: apiKey, models: models}
}

func NewOpenAIWithOAuth(name, baseURL, apiKey, authFile string, models []string) *OpenAIProvider {
	p := &OpenAIProvider{name: name, baseURL: baseURL, apiKey: apiKey, models: models}
	if authFile != "" {
		p.oauthMgr = NewOAuthTokenManager(authFile)
	}
	return p
}

// resolveAPIKey returns the appropriate credential for the current endpoint.
// OAuth token is used for the WHAM endpoint (chatgpt.com/backend-api/codex/responses).
// Static API key is used for the public OpenAI API (api.openai.com).
func (o *OpenAIProvider) resolveAPIKey() (string, error) {
	if o.oauthMgr != nil {
		// WHAM endpoint requires the OAuth access token
		token, err := o.oauthMgr.Token()
		if err == nil {
			return token, nil
		}
		// OAuth failed — fall back to static key if available
		if o.apiKey != "" {
			log.Printf("oauth: falling back to OPENAI_API_KEY (%v)", err)
			return o.apiKey, nil
		}
		return "", err
	}
	if o.apiKey != "" {
		return o.apiKey, nil
	}
	return "", fmt.Errorf("no OpenAI credentials: set OPENAI_API_KEY env var")
}

func (o *OpenAIProvider) Name() string     { return o.name }
func (o *OpenAIProvider) Models() []string { return o.models }

func (o *OpenAIProvider) Handle(w http.ResponseWriter, r *http.Request, rawBody []byte) error {
	var body map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &body); err != nil {
		return fmt.Errorf("openai: parse body: %w", err)
	}

	var isStream bool
	if s, ok := body["stream"]; ok {
		json.Unmarshal(s, &isStream)
	}
	var claudeModel string
	if m, ok := body["model"]; ok {
		json.Unmarshal(m, &claudeModel)
	}

	// OAuth users → WHAM endpoint (chatgpt.com/backend-api/codex/responses).
	// Uses ChatGPT Plus/Pro subscription billing instead of API credits.
	// If OPENAI_API_KEY is also set, API key takes priority via resolveAPIKey().
	if o.oauthMgr != nil {
		responsesBody := o.buildResponsesRequest(body, claudeModel)
		if isStream {
			return o.handleResponsesStream(w, r, responsesBody, claudeModel)
		}
		return o.handleResponsesNonStream(w, r, responsesBody, claudeModel)
	}

	oaiBody := o.buildRequest(body, claudeModel)
	if isStream {
		return o.handleStream(w, r, oaiBody, claudeModel)
	}
	return o.handleNonStream(w, r, oaiBody, claudeModel)
}

// ─── Request translation ──────────────────────────────────────────────────────

func (o *OpenAIProvider) buildRequest(body map[string]json.RawMessage, model string) map[string]interface{} {
	oai := map[string]interface{}{"model": model}

	// generation config
	// gpt-5+ and o-series use max_completion_tokens instead of max_tokens
	maxTokensKey := "max_tokens"
	if strings.HasPrefix(model, "gpt-5") || strings.HasPrefix(model, "o1") || strings.HasPrefix(model, "o3") || strings.HasPrefix(model, "o4") {
		maxTokensKey = "max_completion_tokens"
	}
	if v, ok := body["max_tokens"]; ok {
		var n int
		if json.Unmarshal(v, &n) == nil {
			oai[maxTokensKey] = n
		}
	}
	if v, ok := body["temperature"]; ok {
		var f float64
		if json.Unmarshal(v, &f) == nil {
			oai["temperature"] = f
		}
	}
	if v, ok := body["top_p"]; ok {
		var f float64
		if json.Unmarshal(v, &f) == nil {
			oai["top_p"] = f
		}
	}

	// tools
	if tools := o.buildTools(body); tools != nil {
		oai["tools"] = tools
	}

	// messages: system + conversation
	oai["messages"] = o.buildMessages(body)
	return oai
}

func (o *OpenAIProvider) buildTools(body map[string]json.RawMessage) []interface{} {
	toolsRaw, ok := body["tools"]
	if !ok {
		return nil
	}
	var tools []map[string]interface{}
	if err := json.Unmarshal(toolsRaw, &tools); err != nil {
		return nil
	}
	var out []interface{}
	for _, t := range tools {
		schema := t["input_schema"]
		if schema != nil {
			var s interface{}
			b, _ := json.Marshal(schema)
			json.Unmarshal(b, &s)
			schema = cleanSchema(s) // reuse from gemini.go
		}
		desc, _ := t["description"].(string)
		out = append(out, map[string]interface{}{
			"type": "function",
			"function": map[string]interface{}{
				"name":        t["name"],
				"description": desc,
				"parameters":  schema,
			},
		})
	}
	return out
}

func (o *OpenAIProvider) buildMessages(body map[string]json.RawMessage) []interface{} {
	var msgs []interface{}

	// system → first message
	systemText := ""
	if sys, ok := body["system"]; ok {
		var s string
		if err := json.Unmarshal(sys, &s); err == nil {
			systemText = s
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
				systemText = strings.Join(parts, " ")
			}
		}
	}
	combined := strings.TrimSpace(systemText + "\n\n" + SystemInjection)
	msgs = append(msgs, map[string]interface{}{"role": "system", "content": combined})

	// conversation messages
	var rawMessages []json.RawMessage
	if m, ok := body["messages"]; ok {
		json.Unmarshal(m, &rawMessages)
	}
	for _, rm := range rawMessages {
		var msg map[string]interface{}
		if err := json.Unmarshal(rm, &msg); err != nil {
			continue
		}
		role, _ := msg["role"].(string)
		content := msg["content"]

		switch role {
		case "user":
			// may contain tool_result blocks — split them out
			oaiMsgs := o.userToOAI(content)
			msgs = append(msgs, oaiMsgs...)
		case "assistant":
			oaiMsg := o.assistantToOAI(content)
			msgs = append(msgs, oaiMsg)
		}
	}
	return msgs
}

func (o *OpenAIProvider) userToOAI(content interface{}) []interface{} {
	// string shorthand
	if s, ok := content.(string); ok {
		return []interface{}{map[string]interface{}{"role": "user", "content": s}}
	}

	blocks, _ := content.([]interface{})
	if len(blocks) == 0 {
		// try re-unmarshal
		b, _ := json.Marshal(content)
		json.Unmarshal(b, &blocks)
	}

	var userParts []interface{}
	var toolResults []interface{}

	for _, raw := range blocks {
		block, _ := raw.(map[string]interface{})
		btype, _ := block["type"].(string)
		switch btype {
		case "text":
			userParts = append(userParts, map[string]interface{}{"type": "text", "text": block["text"]})
		case "image":
			src, _ := block["source"].(map[string]interface{})
			if src["type"] == "base64" {
				userParts = append(userParts, map[string]interface{}{
					"type": "image_url",
					"image_url": map[string]interface{}{
						"url": fmt.Sprintf("data:%v;base64,%v", firstStr(src["mediaType"], src["media_type"], "image/png"), src["data"]),
					},
				})
			} else if src["type"] == "url" {
				userParts = append(userParts, map[string]interface{}{
					"type":      "image_url",
					"image_url": map[string]interface{}{"url": src["url"]},
				})
			}
		case "tool_result":
			toolID, _ := block["tool_use_id"].(string)
			resultContent := ""
			switch v := block["content"].(type) {
			case string:
				resultContent = v
			case []interface{}:
				var lines []string
				for _, item := range v {
					if m, ok := item.(map[string]interface{}); ok && m["type"] == "text" {
						lines = append(lines, fmt.Sprintf("%v", m["text"]))
					}
				}
				resultContent = strings.Join(lines, "\n")
			}
			toolResults = append(toolResults, map[string]interface{}{
				"role":         "tool",
				"tool_call_id": toolID,
				"content":      resultContent,
			})
		}
	}

	var out []interface{}
	if len(userParts) > 0 {
		// simplify to string if single text part
		if len(userParts) == 1 {
			if p, ok := userParts[0].(map[string]interface{}); ok && p["type"] == "text" {
				out = append(out, map[string]interface{}{"role": "user", "content": p["text"]})
			} else {
				out = append(out, map[string]interface{}{"role": "user", "content": userParts})
			}
		} else {
			out = append(out, map[string]interface{}{"role": "user", "content": userParts})
		}
	}
	out = append(out, toolResults...)
	return out
}

func (o *OpenAIProvider) assistantToOAI(content interface{}) interface{} {
	blocks, _ := content.([]interface{})
	if len(blocks) == 0 {
		b, _ := json.Marshal(content)
		json.Unmarshal(b, &blocks)
	}

	// string shorthand
	if s, ok := content.(string); ok {
		return map[string]interface{}{"role": "assistant", "content": s}
	}

	var textParts []string
	var toolCalls []interface{}

	for _, raw := range blocks {
		block, _ := raw.(map[string]interface{})
		btype, _ := block["type"].(string)
		switch btype {
		case "text":
			textParts = append(textParts, fmt.Sprintf("%v", block["text"]))
		case "tool_use":
			argsJSON, _ := json.Marshal(block["input"])
			toolID, _ := block["id"].(string)
			toolCalls = append(toolCalls, map[string]interface{}{
				"id":   toolID,
				"type": "function",
				"function": map[string]interface{}{
					"name":      block["name"],
					"arguments": string(argsJSON),
				},
			})
		case "thinking":
			// drop
		}
	}

	msg := map[string]interface{}{"role": "assistant"}
	if len(textParts) > 0 {
		msg["content"] = strings.Join(textParts, "")
	} else {
		msg["content"] = nil
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	return msg
}

// ─── Response translation ─────────────────────────────────────────────────────

func oaiFinishToAnthropic(reason string) string {
	switch reason {
	case "stop":
		return "end_turn"
	case "length":
		return "max_tokens"
	case "tool_calls", "function_call":
		return "tool_use"
	default:
		return "end_turn"
	}
}

func (o *OpenAIProvider) translateResponse(oaiResp map[string]interface{}, claudeModel, reqID string) map[string]interface{} {
	choices, _ := oaiResp["choices"].([]interface{})
	choice := map[string]interface{}{}
	if len(choices) > 0 {
		choice, _ = choices[0].(map[string]interface{})
	}
	msg, _ := choice["message"].(map[string]interface{})
	finishReason, _ := choice["finish_reason"].(string)
	usage, _ := oaiResp["usage"].(map[string]interface{})

	var contentBlocks []interface{}
	if text, ok := msg["content"].(string); ok && text != "" {
		contentBlocks = append(contentBlocks, map[string]interface{}{"type": "text", "text": text})
	}
	if tcs, ok := msg["tool_calls"].([]interface{}); ok {
		for _, tc := range tcs {
			tcMap, _ := tc.(map[string]interface{})
			fn, _ := tcMap["function"].(map[string]interface{})
			argsStr, _ := fn["arguments"].(string)
			var args interface{}
			json.Unmarshal([]byte(argsStr), &args)
			contentBlocks = append(contentBlocks, map[string]interface{}{
				"type":  "tool_use",
				"id":    tcMap["id"],
				"name":  fn["name"],
				"input": args,
			})
		}
	}

	getInt := func(m map[string]interface{}, k string) int {
		if v, ok := m[k].(float64); ok {
			return int(v)
		}
		return 0
	}

	// OpenAI automatic prompt caching: prompt_tokens_details.cached_tokens
	details, _ := usage["prompt_tokens_details"].(map[string]interface{})
	cachedTokens := getInt(details, "cached_tokens")
	if cachedTokens > 0 {
		log.Printf("openai cache savings: %d/%d tokens cached (%.0f%%)",
			cachedTokens, getInt(usage, "prompt_tokens"),
			100*float64(cachedTokens)/float64(max(getInt(usage, "prompt_tokens"), 1)))
	}

	return map[string]interface{}{
		"id":            reqID,
		"type":          "message",
		"role":          "assistant",
		"content":       contentBlocks,
		"model":         claudeModel,
		"stop_reason":   oaiFinishToAnthropic(finishReason),
		"stop_sequence": nil,
		"usage": map[string]interface{}{
			"input_tokens":            getInt(usage, "prompt_tokens"),
			"output_tokens":           getInt(usage, "completion_tokens"),
			"cache_read_input_tokens": cachedTokens,
		},
	}
}

// ─── Non-streaming ────────────────────────────────────────────────────────────

func (o *OpenAIProvider) handleNonStream(w http.ResponseWriter, r *http.Request, oaiBody map[string]interface{}, claudeModel string) error {
	url := strings.TrimRight(o.baseURL, "/") + "/v1/chat/completions"
	b, _ := json.Marshal(oaiBody)
	apiKey, err := o.resolveAPIKey()
	if err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		log.Printf("openai error %d: %s", resp.StatusCode, body)
		http.Error(w, string(body), resp.StatusCode)
		return nil
	}

	var oaiResp map[string]interface{}
	if err := json.Unmarshal(body, &oaiResp); err != nil {
		return err
	}

	reqID := fmt.Sprintf("msg_%x", sha256.Sum256(body))[:28]
	out := o.translateResponse(oaiResp, claudeModel, reqID)
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(out)
}

// ─── Streaming ────────────────────────────────────────────────────────────────

func (o *OpenAIProvider) handleStream(w http.ResponseWriter, r *http.Request, oaiBody map[string]interface{}, claudeModel string) error {
	oaiBody["stream"] = true
	oaiBody["stream_options"] = map[string]interface{}{"include_usage": true}

	url := strings.TrimRight(o.baseURL, "/") + "/v1/chat/completions"
	b, _ := json.Marshal(oaiBody)
	apiKey, err := o.resolveAPIKey()
	if err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		log.Printf("openai stream error %d: %s", resp.StatusCode, body)
		http.Error(w, string(body), resp.StatusCode)
		return nil
	}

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

	// track tool call state: index → {id, name, args_buf}
	type tcState struct {
		id      string
		name    string
		argsBuf strings.Builder
		index   int // anthropic block index
	}
	toolStates := map[int]*tcState{}
	nextBlockIdx := 1

	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}

	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		raw := strings.TrimSpace(line[5:])
		if raw == "" || raw == "[DONE]" {
			continue
		}
		var chunk map[string]interface{}
		if err := json.Unmarshal([]byte(raw), &chunk); err != nil {
			continue
		}

		// usage (sent in final chunk with stream_options)
		if usage, ok := chunk["usage"].(map[string]interface{}); ok {
			if v, ok := usage["prompt_tokens"].(float64); ok {
				inputTokens = int(v)
			}
			if v, ok := usage["completion_tokens"].(float64); ok {
				outputTokens = int(v)
			}
			if details, ok := usage["prompt_tokens_details"].(map[string]interface{}); ok {
				if v, ok := details["cached_tokens"].(float64); ok {
					cacheReadTokens = int(v)
				}
			}
		}

		choices, _ := chunk["choices"].([]interface{})
		if len(choices) == 0 {
			continue
		}
		choice, _ := choices[0].(map[string]interface{})
		delta, _ := choice["delta"].(map[string]interface{})
		finishReason, _ := choice["finish_reason"].(string)
		if finishReason != "" {
			stopReason = oaiFinishToAnthropic(finishReason)
		}

		// text delta
		if text, ok := delta["content"].(string); ok && text != "" {
			if !textBlockOpen {
				// reopen text block (shouldn't happen normally)
				w.Write(sse("content_block_start", map[string]interface{}{
					"type": "content_block_start", "index": 0,
					"content_block": map[string]interface{}{"type": "text", "text": ""},
				}))
				textBlockOpen = true
			}
			w.Write(sse("content_block_delta", map[string]interface{}{
				"type": "content_block_delta", "index": 0,
				"delta": map[string]interface{}{"type": "text_delta", "text": text},
			}))
			flush()
		}

		// tool call deltas
		if tcs, ok := delta["tool_calls"].([]interface{}); ok {
			for _, tc := range tcs {
				tcMap, _ := tc.(map[string]interface{})
				oaiIdx := 0
				if v, ok := tcMap["index"].(float64); ok {
					oaiIdx = int(v)
				}

				state, exists := toolStates[oaiIdx]
				if !exists {
					// first chunk for this tool call: close text block, open tool block
					if textBlockOpen {
						w.Write(sse("content_block_stop", map[string]interface{}{"type": "content_block_stop", "index": 0}))
						textBlockOpen = false
					}
					id, _ := tcMap["id"].(string)
					fn, _ := tcMap["function"].(map[string]interface{})
					name, _ := fn["name"].(string)
					state = &tcState{id: id, name: name, index: nextBlockIdx}
					toolStates[oaiIdx] = state
					nextBlockIdx++
					w.Write(sse("content_block_start", map[string]interface{}{
						"type": "content_block_start", "index": state.index,
						"content_block": map[string]interface{}{
							"type": "tool_use", "id": id, "name": name, "input": map[string]interface{}{},
						},
					}))
				}

				// accumulate args
				if fn, ok := tcMap["function"].(map[string]interface{}); ok {
					if args, ok := fn["arguments"].(string); ok && args != "" {
						state.argsBuf.WriteString(args)
						w.Write(sse("content_block_delta", map[string]interface{}{
							"type": "content_block_delta", "index": state.index,
							"delta": map[string]interface{}{"type": "input_json_delta", "partial_json": args},
						}))
					}
				}
				flush()
			}
		}
	}

	// close open tool blocks
	for _, state := range toolStates {
		w.Write(sse("content_block_stop", map[string]interface{}{"type": "content_block_stop", "index": state.index}))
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
	w.Write(sse("message_stop", map[string]interface{}{"type": "message_stop"}))
	if flusher != nil {
		flusher.Flush()
	}
	if cacheReadTokens > 0 {
		log.Printf("openai cache savings: %d/%d tokens cached (%.0f%%)",
			cacheReadTokens, inputTokens, 100*float64(cacheReadTokens)/float64(max(inputTokens, 1)))
	}
	log.Printf("openai stream done: in=%d out=%d cache=%d stop=%s", inputTokens, outputTokens, cacheReadTokens, stopReason)
	return nil
}

// whamCallID normalises a tool-call ID to the fc_ prefix required by WHAM.
// Anthropic uses toolu_ and OAI Chat Completions uses call_; WHAM needs fc_.
func whamCallID(id string) string {
	if strings.HasPrefix(id, "fc_") {
		return id
	}
	if strings.HasPrefix(id, "call_") {
		return "fc_" + id[5:]
	}
	if strings.HasPrefix(id, "toolu_") {
		return "fc_" + id[6:]
	}
	return "fc_" + id
}

// ─── Responses API (OAuth / ChatGPT subscription billing) ────────────────────

func (o *OpenAIProvider) buildResponsesRequest(body map[string]json.RawMessage, model string) map[string]interface{} {
	req := map[string]interface{}{"model": model}

	// system → instructions (top-level field in Responses API)
	instructions := ""
	if sys, ok := body["system"]; ok {
		var s string
		if json.Unmarshal(sys, &s) == nil {
			instructions = s
		} else {
			var blocks []map[string]interface{}
			if json.Unmarshal(sys, &blocks) == nil {
				var parts []string
				for _, b := range blocks {
					if b["type"] == "text" {
						if t, ok := b["text"].(string); ok {
							parts = append(parts, t)
						}
					}
				}
				instructions = strings.Join(parts, " ")
			}
		}
	}
	req["instructions"] = strings.TrimSpace(instructions + "\n\n" + SystemInjection)

	// generation params — Responses API uses max_output_tokens (WHAM doesn't support it)
	if o.oauthMgr == nil {
		if v, ok := body["max_tokens"]; ok {
			var n int
			if json.Unmarshal(v, &n) == nil {
				req["max_output_tokens"] = n
			}
		}
	}
	if v, ok := body["temperature"]; ok {
		var f float64
		if json.Unmarshal(v, &f) == nil {
			req["temperature"] = f
		}
	}
	if v, ok := body["top_p"]; ok {
		var f float64
		if json.Unmarshal(v, &f) == nil {
			req["top_p"] = f
		}
	}

	if tools := o.buildResponsesTools(body); tools != nil {
		req["tools"] = tools
	}

	req["input"] = o.buildResponsesInput(body)
	req["store"] = false // required by WHAM (chatgpt.com/backend-api/codex) endpoint
	return req
}

// buildResponsesTools converts Anthropic tools to Responses API flat function format.
func (o *OpenAIProvider) buildResponsesTools(body map[string]json.RawMessage) []interface{} {
	toolsRaw, ok := body["tools"]
	if !ok {
		return nil
	}
	var tools []map[string]interface{}
	if err := json.Unmarshal(toolsRaw, &tools); err != nil {
		return nil
	}
	var out []interface{}
	for _, t := range tools {
		schema := t["input_schema"]
		if schema != nil {
			var s interface{}
			b, _ := json.Marshal(schema)
			json.Unmarshal(b, &s)
			schema = cleanSchema(s)
		}
		desc, _ := t["description"].(string)
		out = append(out, map[string]interface{}{
			"type":        "function",
			"name":        t["name"],
			"description": desc,
			"parameters":  schema,
		})
	}
	return out
}

func (o *OpenAIProvider) buildResponsesInput(body map[string]json.RawMessage) []interface{} {
	var input []interface{}
	var rawMessages []json.RawMessage
	if m, ok := body["messages"]; ok {
		json.Unmarshal(m, &rawMessages)
	}
	for _, rm := range rawMessages {
		var msg map[string]interface{}
		if err := json.Unmarshal(rm, &msg); err != nil {
			continue
		}
		role, _ := msg["role"].(string)
		switch role {
		case "user":
			input = append(input, o.userToResponsesInput(msg["content"])...)
		case "assistant":
			input = append(input, o.assistantToResponsesInput(msg["content"])...)
		}
	}
	return input
}

func (o *OpenAIProvider) userToResponsesInput(content interface{}) []interface{} {
	if s, ok := content.(string); ok {
		return []interface{}{map[string]interface{}{
			"role":    "user",
			"content": []interface{}{map[string]interface{}{"type": "input_text", "text": s}},
		}}
	}

	blocks, _ := content.([]interface{})
	if len(blocks) == 0 {
		b, _ := json.Marshal(content)
		json.Unmarshal(b, &blocks)
	}

	var userContent []interface{}
	var toolOutputs []interface{}

	for _, raw := range blocks {
		block, _ := raw.(map[string]interface{})
		btype, _ := block["type"].(string)
		switch btype {
		case "text":
			userContent = append(userContent, map[string]interface{}{"type": "input_text", "text": block["text"]})
		case "image":
			src, _ := block["source"].(map[string]interface{})
			if src["type"] == "base64" {
				userContent = append(userContent, map[string]interface{}{
					"type":      "input_image",
					"image_url": fmt.Sprintf("data:%v;base64,%v", firstStr(src["mediaType"], src["media_type"], "image/png"), src["data"]),
					"detail":    "auto",
				})
			} else if src["type"] == "url" {
				userContent = append(userContent, map[string]interface{}{
					"type":      "input_image",
					"image_url": src["url"],
					"detail":    "auto",
				})
			}
		case "tool_result":
			toolID, _ := block["tool_use_id"].(string)
			resultContent := ""
			switch v := block["content"].(type) {
			case string:
				resultContent = v
			case []interface{}:
				var lines []string
				for _, item := range v {
					if m, ok := item.(map[string]interface{}); ok && m["type"] == "text" {
						lines = append(lines, fmt.Sprintf("%v", m["text"]))
					}
				}
				resultContent = strings.Join(lines, "\n")
			}
			toolOutputs = append(toolOutputs, map[string]interface{}{
				"type":    "function_call_output",
				"call_id": whamCallID(toolID),
				"output":  resultContent,
			})
		}
	}

	var out []interface{}
	if len(userContent) > 0 {
		out = append(out, map[string]interface{}{"role": "user", "content": userContent})
	}
	out = append(out, toolOutputs...)
	return out
}

func (o *OpenAIProvider) assistantToResponsesInput(content interface{}) []interface{} {
	if s, ok := content.(string); ok {
		return []interface{}{map[string]interface{}{
			"role":    "assistant",
			"content": []interface{}{map[string]interface{}{"type": "output_text", "text": s}},
		}}
	}

	blocks, _ := content.([]interface{})
	if len(blocks) == 0 {
		b, _ := json.Marshal(content)
		json.Unmarshal(b, &blocks)
	}

	var out []interface{}
	var textParts []string
	var toolCalls []interface{}

	for _, raw := range blocks {
		block, _ := raw.(map[string]interface{})
		btype, _ := block["type"].(string)
		switch btype {
		case "text":
			textParts = append(textParts, fmt.Sprintf("%v", block["text"]))
		case "tool_use":
			argsJSON, _ := json.Marshal(block["input"])
			id, _ := block["id"].(string)
			wid := whamCallID(id)
			toolCalls = append(toolCalls, map[string]interface{}{
				"type":      "function_call",
				"id":        wid,
				"call_id":   wid,
				"name":      block["name"],
				"arguments": string(argsJSON),
			})
		}
	}

	if len(textParts) > 0 {
		out = append(out, map[string]interface{}{
			"role":    "assistant",
			"content": []interface{}{map[string]interface{}{"type": "output_text", "text": strings.Join(textParts, "")}},
		})
	}
	out = append(out, toolCalls...)
	return out
}

func (o *OpenAIProvider) responsesURL() string {
	if o.oauthMgr != nil {
		return "https://chatgpt.com/backend-api/codex/responses"
	}
	return strings.TrimRight(o.baseURL, "/") + "/v1/responses"
}

func (o *OpenAIProvider) handleResponsesNonStream(w http.ResponseWriter, r *http.Request, reqBody map[string]interface{}, claudeModel string) error {
	// WHAM endpoint (chatgpt.com) only supports streaming — collect SSE and assemble response.
	if o.oauthMgr != nil {
		return o.handleResponsesNonStreamViaSSE(w, r, reqBody, claudeModel)
	}

	url := o.responsesURL()
	b, _ := json.Marshal(reqBody)
	apiKey, err := o.resolveAPIKey()
	if err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		log.Printf("openai responses error %d: %s", resp.StatusCode, body)
		http.Error(w, string(body), resp.StatusCode)
		return nil
	}

	var respData map[string]interface{}
	if err := json.Unmarshal(body, &respData); err != nil {
		return err
	}

	reqID, _ := respData["id"].(string)
	if reqID == "" {
		reqID = fmt.Sprintf("msg_%x", sha256.Sum256(body))[:28]
	}
	out := o.translateResponsesAPIResponse(respData, claudeModel, reqID)
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(out)
}

// handleResponsesNonStreamViaSSE streams from WHAM and reassembles a non-streaming response.
func (o *OpenAIProvider) handleResponsesNonStreamViaSSE(w http.ResponseWriter, r *http.Request, reqBody map[string]interface{}, claudeModel string) error {
	reqBody["stream"] = true
	url := o.responsesURL()
	b, _ := json.Marshal(reqBody)
	apiKey, err := o.resolveAPIKey()
	if err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	if accountID := o.oauthMgr.AccountID(); accountID != "" {
		req.Header.Set("ChatGPT-Account-Id", accountID)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		log.Printf("openai responses (wham) error %d: %s", resp.StatusCode, body)
		http.Error(w, string(body), resp.StatusCode)
		return nil
	}

	// Collect SSE events into assembled response
	var textBuf strings.Builder
	var toolCalls []interface{}
	inputTokens, outputTokens := 0, 0
	stopReason := "end_turn"
	reqID := fmt.Sprintf("msg_%x", sha256.Sum256([]byte(time.Now().String())))[:28]

	// tool call state: call_id → arguments buffer
	type tcBuf struct {
		callID string
		name   string
		args   strings.Builder
	}
	tcMap := map[string]*tcBuf{}

	var curEventType string
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 1<<20), 10<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event:") {
			curEventType = strings.TrimSpace(line[6:])
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		raw := strings.TrimSpace(line[5:])
		if raw == "" || raw == "[DONE]" {
			continue
		}
		var event map[string]interface{}
		if json.Unmarshal([]byte(raw), &event) != nil {
			continue
		}
		eventType, _ := event["type"].(string)
		if eventType == "" {
			eventType = curEventType
		}
		curEventType = ""
		switch eventType {
		case "response.output_text.delta":
			if delta, ok := event["delta"].(string); ok {
				textBuf.WriteString(delta)
			}
		case "response.output_item.added":
			item, _ := event["item"].(map[string]interface{})
			if item["type"] == "function_call" {
				callID, _ := item["call_id"].(string)
				if callID == "" {
					callID, _ = item["id"].(string)
				}
				name, _ := item["name"].(string)
				tcMap[callID] = &tcBuf{callID: callID, name: name}
				stopReason = "tool_use"
			}
		case "response.function_call_arguments.delta":
			callID, _ := event["call_id"].(string)
			delta, _ := event["delta"].(string)
			if buf, ok := tcMap[callID]; ok {
				buf.args.WriteString(delta)
			}
		case "response.done":
			respObj, _ := event["response"].(map[string]interface{})
			if usage, ok := respObj["usage"].(map[string]interface{}); ok {
				if v, ok := usage["input_tokens"].(float64); ok {
					inputTokens = int(v)
				}
				if v, ok := usage["output_tokens"].(float64); ok {
					outputTokens = int(v)
				}
			}
			if id, ok := respObj["id"].(string); ok && id != "" {
				reqID = id
			}
			if status, _ := respObj["status"].(string); status == "incomplete" {
				stopReason = "max_tokens"
			}
		}
	}

	var contentBlocks []interface{}
	if textBuf.Len() > 0 {
		contentBlocks = append(contentBlocks, map[string]interface{}{"type": "text", "text": textBuf.String()})
	}
	for _, tc := range tcMap {
		var args interface{}
		json.Unmarshal([]byte(tc.args.String()), &args)
		toolCalls = append(toolCalls, map[string]interface{}{
			"type": "tool_use", "id": tc.callID, "name": tc.name, "input": args,
		})
	}
	contentBlocks = append(contentBlocks, toolCalls...)

	out := map[string]interface{}{
		"id": reqID, "type": "message", "role": "assistant",
		"content": contentBlocks, "model": claudeModel,
		"stop_reason": stopReason, "stop_sequence": nil,
		"usage": map[string]interface{}{
			"input_tokens": inputTokens, "output_tokens": outputTokens,
		},
	}
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(out)
}

func (o *OpenAIProvider) translateResponsesAPIResponse(resp map[string]interface{}, claudeModel, reqID string) map[string]interface{} {
	output, _ := resp["output"].([]interface{})
	usage, _ := resp["usage"].(map[string]interface{})

	var contentBlocks []interface{}
	stopReason := "end_turn"

	for _, item := range output {
		itemMap, _ := item.(map[string]interface{})
		itemType, _ := itemMap["type"].(string)
		switch itemType {
		case "message":
			parts, _ := itemMap["content"].([]interface{})
			for _, p := range parts {
				pm, _ := p.(map[string]interface{})
				if pm["type"] == "output_text" {
					if text, ok := pm["text"].(string); ok && text != "" {
						contentBlocks = append(contentBlocks, map[string]interface{}{"type": "text", "text": text})
					}
				}
			}
		case "function_call":
			argsStr, _ := itemMap["arguments"].(string)
			var args interface{}
			json.Unmarshal([]byte(argsStr), &args)
			callID, _ := itemMap["call_id"].(string)
			if callID == "" {
				callID, _ = itemMap["id"].(string)
			}
			contentBlocks = append(contentBlocks, map[string]interface{}{
				"type":  "tool_use",
				"id":    callID,
				"name":  itemMap["name"],
				"input": args,
			})
			stopReason = "tool_use"
		}
	}

	getInt := func(m map[string]interface{}, k string) int {
		if v, ok := m[k].(float64); ok {
			return int(v)
		}
		return 0
	}
	if status, _ := resp["status"].(string); status == "incomplete" {
		stopReason = "max_tokens"
	}

	return map[string]interface{}{
		"id":            reqID,
		"type":          "message",
		"role":          "assistant",
		"content":       contentBlocks,
		"model":         claudeModel,
		"stop_reason":   stopReason,
		"stop_sequence": nil,
		"usage": map[string]interface{}{
			"input_tokens":  getInt(usage, "input_tokens"),
			"output_tokens": getInt(usage, "output_tokens"),
		},
	}
}

func (o *OpenAIProvider) handleResponsesStream(w http.ResponseWriter, r *http.Request, reqBody map[string]interface{}, claudeModel string) error {
	reqBody["stream"] = true
	url := o.responsesURL()
	b, _ := json.Marshal(reqBody)
	apiKey, err := o.resolveAPIKey()
	if err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, url, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	if o.oauthMgr != nil {
		if accountID := o.oauthMgr.AccountID(); accountID != "" {
			req.Header.Set("ChatGPT-Account-Id", accountID)
		}
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		log.Printf("openai responses stream error %d: %s", resp.StatusCode, body)
		http.Error(w, string(body), resp.StatusCode)
		return nil
	}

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

	inputTokens, outputTokens := 0, 0
	stopReason := "end_turn"
	textBlockOpen := true

	type tcState struct {
		callID string
		index  int
	}
	toolStates := map[string]*tcState{}
	nextBlockIdx := 1

	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}

	var currentEventType string
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 1<<20), 10<<20) // 10MB: WHAM data lines can be large
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event:") {
			currentEventType = strings.TrimSpace(line[6:])
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		raw := strings.TrimSpace(line[5:])
		if raw == "" || raw == "[DONE]" {
			continue
		}
		var event map[string]interface{}
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			continue
		}

		// Support both SSE event: header and JSON type field
		eventType, _ := event["type"].(string)
		if eventType == "" {
			eventType = currentEventType
		}
		currentEventType = ""

		switch eventType {

		case "response.output_text.delta":
			delta, _ := event["delta"].(string)
			if delta != "" {
				if !textBlockOpen {
					w.Write(sse("content_block_start", map[string]interface{}{
						"type": "content_block_start", "index": 0,
						"content_block": map[string]interface{}{"type": "text", "text": ""},
					}))
					textBlockOpen = true
				}
				w.Write(sse("content_block_delta", map[string]interface{}{
					"type": "content_block_delta", "index": 0,
					"delta": map[string]interface{}{"type": "text_delta", "text": delta},
				}))
				flush()
			}

		case "response.output_item.added":
			item, _ := event["item"].(map[string]interface{})
			if item["type"] == "function_call" {
				if textBlockOpen {
					w.Write(sse("content_block_stop", map[string]interface{}{"type": "content_block_stop", "index": 0}))
					textBlockOpen = false
				}
				callID, _ := item["call_id"].(string)
				if callID == "" {
					callID, _ = item["id"].(string)
				}
				name, _ := item["name"].(string)
				state := &tcState{callID: callID, index: nextBlockIdx}
				toolStates[callID] = state
				nextBlockIdx++
				w.Write(sse("content_block_start", map[string]interface{}{
					"type": "content_block_start", "index": state.index,
					"content_block": map[string]interface{}{
						"type": "tool_use", "id": callID, "name": name, "input": map[string]interface{}{},
					},
				}))
				stopReason = "tool_use"
				flush()
			}

		case "response.function_call_arguments.delta":
			callID, _ := event["call_id"].(string)
			delta, _ := event["delta"].(string)
			if state, ok := toolStates[callID]; ok && delta != "" {
				w.Write(sse("content_block_delta", map[string]interface{}{
					"type": "content_block_delta", "index": state.index,
					"delta": map[string]interface{}{"type": "input_json_delta", "partial_json": delta},
				}))
				flush()
			}

		case "response.done":
			respObj, _ := event["response"].(map[string]interface{})
			if usage, ok := respObj["usage"].(map[string]interface{}); ok {
				if v, ok := usage["input_tokens"].(float64); ok {
					inputTokens = int(v)
				}
				if v, ok := usage["output_tokens"].(float64); ok {
					outputTokens = int(v)
				}
			}
			if status, _ := respObj["status"].(string); status == "incomplete" {
				stopReason = "max_tokens"
			}
		}
	}

	for _, state := range toolStates {
		w.Write(sse("content_block_stop", map[string]interface{}{"type": "content_block_stop", "index": state.index}))
	}
	if textBlockOpen {
		w.Write(sse("content_block_stop", map[string]interface{}{"type": "content_block_stop", "index": 0}))
	}

	w.Write(sse("message_delta", map[string]interface{}{
		"type":  "message_delta",
		"delta": map[string]interface{}{"stop_reason": stopReason, "stop_sequence": nil},
		"usage": map[string]interface{}{"output_tokens": outputTokens},
	}))
	w.Write(sse("message_stop", map[string]interface{}{"type": "message_stop"}))
	if flusher != nil {
		flusher.Flush()
	}
	if err := scanner.Err(); err != nil {
		log.Printf("[wham] scanner error: %v", err)
	}
	log.Printf("openai responses stream done: in=%d out=%d stop=%s", inputTokens, outputTokens, stopReason)
	return nil
}
