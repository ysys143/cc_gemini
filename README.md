# claude-code-proxy

Multi-provider proxy for Claude Code. Routes Anthropic Messages API requests to Gemini, GLM, Alibaba DashScope, OpenAI, or native Anthropic — selected by model name.

```
Claude Code → Anthropic Messages API → claude-code-proxy → Gemini / GLM / Alibaba / OpenAI / Anthropic
```

## Providers

| Provider | Type | Models |
|----------|------|--------|
| Google Gemini | `gemini` | `gemini-3.1-pro-preview`, `gemini-3.1-flash-lite-preview`, `gemini-3-flash-preview` |
| GLM (z.ai) | `passthrough` | `glm-5`, `glm-4.7` |
| Alibaba DashScope | `passthrough` | `kimi-k2.5`, `qwen3-coder-plus`, `MiniMax-M2.5` |
| Anthropic | `anthropic` | `claude-opus-4-6`, `claude-sonnet-4-6`, `claude-haiku-4-5` |
| OpenAI | `openai` | `gpt-5.4`, `gpt-5.3-codex` |

Edit `providers.json` to add or remove providers/models.

## Setup

### 1. Build

```bash
go build -o claude-code-proxy ./cmd/main.go
```

### 2. API Keys

Set the keys for providers you want to use:

```bash
# ~/.oh-my-zsh/custom/apikey.env  (or any env file sourced at shell init)
export GEMINI_API_KEY=...
export ZHIPU_API_KEY=...
export ALIBABA_API_KEY=...
export ANTHROPIC_API_KEY=...
export OPENAI_API_KEY=...       # optional if using codex OAuth (~/.codex/auth.json)
```

Providers without a key are skipped at startup.

### 3. Shell Integration

Source `proxy-alias.zsh` in your shell config:

```zsh
# ~/.zshrc  or  ~/.oh-my-zsh/custom/proxy-alias.zsh
source /path/to/cc_gemini/proxy-alias.zsh
```

Set the proxy directory if different from the default:

```zsh
export CC_PROXY_DIR="$HOME/Documents/GitHub/cc_gemini"
source "$CC_PROXY_DIR/proxy-alias.zsh"
```

## Usage

### `claude` — Anthropic Max direct + provider flags

```zsh
claude                    # Anthropic Max (direct, no proxy)
claude -g                 # Google Gemini
claude -gl                # GLM
claude -k                 # Kimi (Alibaba)
claude -q                 # Qwen3 Coder Plus
claude -m                 # MiniMax M2.5
```

Flags compose with standard Claude Code flags:

```zsh
claude -gy                # Gemini + --dangerously-skip-permissions
claude -cy                # --continue + --dangerously-skip-permissions (direct)
claude -g -p "prompt"     # Gemini headless
```

### `ccp` / `cccp` — proxy entry point

`ccp` starts the proxy and sets `ANTHROPIC_BASE_URL`. Inside the session, `/model` shows all registered provider models and can be switched mid-session.

> **Note:** `-p` is not used as a provider flag — it passes through to claude as `--print` (headless mode).

```zsh
ccp                       # gemini default (interactive)
ccp -g                    # gemini
ccp -gl                   # glm-5
ccp -k                    # kimi-k2.5
ccp -q                    # qwen3-coder-plus
ccp -m                    # MiniMax-M2.5
ccp -o                    # gpt-4o
ccp -p "prompt"           # headless (--print) via proxy

cccp                      # ccp + --continue + --dangerously-skip-permissions
cccp -gl                  # glm + continue + yolo
cccp -p "prompt"          # headless + continue + yolo
```

## Context Caching

### Gemini — explicit `cachedContents` API

Conversation history is cached server-side. Requires ≥ 32K tokens (~50K chars).

```
Turn 2+:  messages[:N-1]  →  cachedContents (system + history)
          messages[N]     →  fresh (current user message only)
```

Cache is keyed by `sha256(model + system + history)`. Hits are logged:

```
ctx_cache created: cachedContents/xxx  turns=4  ~82340 chars
ctx_cache hit: cachedContents/xxx
```

| Env var | Default | Description |
|---------|---------|-------------|
| `GEMINI_CACHE_TTL` | `3600` | TTL in seconds |
| `GEMINI_CACHE_MIN_CHARS` | `50000` | Min content size before caching |

### OpenAI — automatic prompt caching

OpenAI caches repeated prompt prefixes transparently (≥ 1024 tokens). Cached token count is mapped to `cache_read_input_tokens` in the Anthropic response.

### OpenAI — OAuth (codex)

If `~/.codex/auth.json` exists (created by `@openai/codex`), the proxy uses its `access_token` automatically, with auto-refresh via the OpenAI OAuth endpoint. Falls back to `OPENAI_API_KEY` if refresh fails.

## Configuration

`providers.json` — list of provider configs:

```json
[
  {
    "name": "gemini",
    "type": "gemini",
    "base_url": "https://generativelanguage.googleapis.com/v1beta",
    "api_key_env": "GEMINI_API_KEY",
    "models": ["gemini-3.1-pro-preview"]
  },
  {
    "name": "openai",
    "type": "openai",
    "base_url": "https://api.openai.com",
    "api_key_env": "OPENAI_API_KEY",
    "auth_file": "~/.codex/auth.json",
    "models": ["gpt-4o", "gpt-4o-mini", "o3", "o4-mini"]
  }
]
```

| Field | Description |
|-------|-------------|
| `type` | `gemini` \| `passthrough` \| `anthropic` \| `openai` |
| `api_key_env` | Env var name for the API key |
| `auth_file` | (OpenAI only) Path to codex OAuth file |

## Files

| File | Description |
|------|-------------|
| `cmd/main.go` | Entry point — loads providers, starts HTTP server |
| `internal/provider/gemini.go` | Gemini translation + context caching |
| `internal/provider/openai.go` | OpenAI translation + streaming tool calls |
| `internal/provider/openai_auth.go` | OAuth token manager (codex auth) |
| `internal/provider/passthrough.go` | Passthrough for Anthropic-compatible APIs |
| `internal/router/router.go` | Model-name based routing |
| `internal/config/config.go` | providers.json loader |
| `providers.json` | Provider/model configuration |
| `claude-code-proxy.sh` | Launcher — builds binary, starts proxy, runs claude |
| `proxy-alias.zsh` | Shell integration (`claude` wrapper + `ccp`) |
| `docs/cache-analysis.md` | Cache strategy comparison (Gemini / OpenAI Chat / OpenAI Responses API) |
