# Context Cache Strategy Analysis

## Overview

This document compares three context caching strategies used by major AI providers,
and describes how `claude-code-proxy` implements or plans to implement each.

---

## 1. Gemini -- Explicit cachedContents API

**Reference**: `internal/provider/gemini.go`

### How it works

Gemini requires an explicit API call to create a cached content resource before use.

```
POST /v1beta/cachedContents?key={API_KEY}
{
  "model": "models/gemini-3.1-pro-preview",
  "systemInstruction": { "parts": [{"text": "..."}] },
  "contents": [ ...previous turns... ],
  "ttl": "3600s"
}
-> { "name": "cachedContents/abc123", "expireTime": "..." }
```

Subsequent requests reference the cache by name:
```
POST /v1beta/models/{model}:generateContent
{
  "cachedContent": "cachedContents/abc123",   // reference only
  "contents": [ ...current turn only... ],     // fresh content
  "tools": [ ... ]                             // tools NOT cached (vary per turn)
}
```

### Split strategy

Claude Code marks the current user turn with `cache_control` in content blocks.
The proxy scans messages backward to find this marker (`_find_cache_split`),
then caches everything before it (`messages[:split]`) as stable history.

### In-memory deduplication

Cache entries are keyed by `sha256(model + system + cached_contents)`.
This prevents duplicate cache creation when the same history is re-submitted.
Entries expire with a 5-minute safety buffer before the TTL.

### Minimum threshold

Gemini requires >= 32K tokens to create a cache (~50K serialized chars in our config).
Requests below this threshold are sent as full uncached requests.

### Error handling

On HTTP 400/404 from a cached request, the cache entry is invalidated and
the request is automatically retried as a full uncached request.

---

## 2. OpenAI Chat Completions -- Automatic Prompt Caching

**Reference**: `internal/provider/openai.go`

### How it works

OpenAI automatically caches repeated prompt prefixes with no API changes needed.
There is no explicit cache creation step. Caching is transparent and server-side.

Eligible models: `gpt-4o`, `gpt-4o-mini`, `o3`, `o4-mini` (and others).

The cache is active when:
- The prompt prefix is identical across requests (same bytes, same order)
- The prefix is >= 1024 tokens
- The request is made within ~5-10 minutes of the original (sliding window)

### How to observe it

The cache hit is reported in the response usage field:

```json
{
  "usage": {
    "prompt_tokens": 5000,
    "completion_tokens": 200,
    "prompt_tokens_details": {
      "cached_tokens": 4000     // <- tokens served from cache
    }
  }
}
```

Our proxy maps this to the Anthropic `cache_read_input_tokens` field:

```go
details, _ := usage["prompt_tokens_details"].(map[string]interface{})
cachedTokens := getInt(details, "cached_tokens")
// -> mapped to "cache_read_input_tokens" in Anthropic response
```

### Implications for multi-turn conversations

Because Claude Code sends full conversation history each turn (Anthropic Messages API format),
the stable prefix (system prompt + earlier turns) will often be cache-eligible.
No proxy intervention is required -- OpenAI handles this transparently.

---

## 3. OpenAI Responses API -- previous_response_id Chain

**Status**: [NOT IMPLEMENTED] -- design documented here for future reference.

This is the approach used by `@openai/codex` CLI (native Rust binary).

### How it works

The Responses API (`POST /v1/responses`) is stateful: OpenAI stores each response
server-side and allows the next request to link back to it via `previous_response_id`.

```
# Turn 1
POST /v1/responses
{
  "model": "gpt-4o",
  "input": [ { "role": "user", "content": "Hello" } ],
  "store": true
}
-> { "id": "resp_abc", "output": [...] }

# Turn 2 -- only send the NEW message
POST /v1/responses
{
  "model": "gpt-4o",
  "input": [ { "role": "user", "content": "Follow-up question" } ],
  "previous_response_id": "resp_abc",   // links to previous turn
  "store": true
}
-> { "id": "resp_def", "output": [...] }
```

OpenAI reconstructs the full context server-side using the ID chain.
This eliminates the need to retransmit prior turns entirely.

### Comparison with other strategies

| Property | Gemini cachedContents | OAI Chat Completions | OAI Responses API |
|---|---|---|---|
| Client sends history | Partial (fresh turn only) | Full every time | New turn only |
| Cache lifecycle | Explicit TTL (1 hour) | ~5-10 min sliding | Persistent (store=true) |
| Cache granularity | System + N turns | Prefix tokens only | Full response chain |
| Requires proxy logic | Yes (split + cache call) | No | Yes (ID tracking) |
| Bandwidth savings | High | None (tokens still counted) | Highest |

### Proposed proxy design (future)

```go
// conversation store: convKey -> last response_id
// convKey = sha256(model + system_prompt)
type responsesStore struct {
    mu      sync.Mutex
    entries map[string]string  // convKey -> response_id
}

// Request format
body := map[string]interface{}{
    "model":               model,
    "input":               currentTurnMessages,  // new turn only
    "previous_response_id": lastResponseID,      // from store
    "store":               true,
}
// On response: store resp["id"] for next turn
```

This would require a separate endpoint handler since the Responses API
input/output schema differs significantly from Chat Completions.
Opt-in per model via `providers.json`: `"cache": "responses"`.

---

## Summary

| Provider | Strategy | Proxy implementation |
|---|---|---|
| Gemini | Explicit cachedContents | gemini.go -- full implementation |
| OpenAI Chat | Automatic prefix caching | openai.go -- cached_tokens mapped |
| OpenAI Responses | previous_response_id chain | [NOT IMPLEMENTED] -- see design above |
| GLM (z.ai) | Passthrough (Anthropic-compat) | passthrough.go |
| Alibaba DashScope | Passthrough (Anthropic-compat) | passthrough.go |
