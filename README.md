# claude-code-proxy

Claude Code를 다양한 AI 공급자와 연결하는 로컬 프록시. Claude Code는 항상 Anthropic Messages API로 요청을 보내고, 프록시가 모델 이름을 보고 적절한 공급자로 라우팅한다.

```
Claude Code
    │  Anthropic Messages API (localhost:9099)
    ▼
claude-code-proxy
    ├── gemini    → Google Gemini API        (프로토콜 변환 + Context Caching)
    ├── openai    → OpenAI API               (프로토콜 변환 + OAuth 자동 갱신)
    ├── passthrough → Anthropic-compatible   (GLM, Alibaba DashScope 등)
    └── anthropic → Anthropic API            (직접 포워드)
```

## 핵심 기능

| 기능 | 설명 |
|------|------|
| **Multi-provider 라우팅** | 모델 이름으로 자동 라우팅. 정확히 일치하지 않아도 fuzzy match |
| **Secret Scrubbing** | 요청 body의 API key를 placeholder로 치환 후 전송, 응답에서 복원 |
| **Context Caching** | Gemini explicit cache / OpenAI 자동 prefix cache |
| **Per-session 모델 오버라이드** | 세션별로 모델을 독립적으로 변경 (`/ccp:use`) |
| **요청/응답 덤프** | 전체 트래픽 캡처 + HTML 뷰어 자동 생성 |
| **OAuth 자동 갱신** | OpenAI Codex OAuth 토큰 자동 refresh |
| **쉘 플래그 통합** | `-g`, `-gl`, `-k` 등 단일 플래그로 공급자 전환 |

## Providers

| Provider | Type | Models |
|----------|------|--------|
| Google Gemini | `gemini` | `gemini-3.8-flash`, `gemini-3.1-pro-preview`, `gemini-3.1-flash-lite-preview`, `gemini-3-flash-preview` |
| GLM (z.ai) | `passthrough` | `glm-5`, `glm-4.7` |
| Alibaba DashScope | `passthrough` | `kimi-k2.5`, `qwen3-coder-plus`, `MiniMax-M2.5` |
| Anthropic | `anthropic` | `claude-opus-4-6`, `claude-sonnet-4-6`, `claude-haiku-4-5` |
| OpenAI | `openai` | `gpt-5.4`, `gpt-5.3-codex` |
| OpenRouter | `passthrough` | `deepseek/deepseek-v4.1-flash` |
| DeepSeek API | `passthrough` | `deepseek-flash` |

Edit `~/.ccp/config.json` (or `providers.json`) to add or remove providers/models.

## Setup

### 1. API Keys

Set the keys for providers you want to use:

```bash
# ~/.oh-my-zsh/custom/apikey.env (claude-code-proxy.sh loads this automatically)
export GEMINI_API_KEY=...
export OPENROUTER_API_KEY=...
export DEEPSEEK_API_KEY=...
export ZHIPU_API_KEY=...
export ALIBABA_API_KEY=...
export ANTHROPIC_API_KEY=...
export OPENAI_API_KEY=...       # optional if using codex OAuth (~/.codex/auth.json)
```

Providers without a key are skipped at startup.

### 2. Shell Integration

Source `proxy-alias.zsh` in your shell config:

```zsh
# ~/.zshrc  or  ~/.oh-my-zsh/custom/proxy-alias.zsh
source /path/to/cc_gemini/proxy-alias.zsh
```

### 3. Initialize

```bash
ccp init
```

This creates the `~/.ccp/` home directory:

```
~/.ccp/
├── config.json              # providers config (copied from source)
├── source                   # source directory path (for auto-rebuild)
├── bin/
│   └── claude-code-proxy    # compiled binary
├── sessions/
│   └── {session-id}/        # per-session data
│       ├── model            # model override
│       ├── dumps/           # request/response JSON dumps
│       └── message.html     # auto-generated analysis viewer
└── logs/
    └── proxy.log            # shared proxy log
```

Slash commands (`/ccp:models`, `/ccp:switch`, `/ccp:use`) are installed to `~/.claude/commands/ccp/`.

## Usage

### `claude` — Anthropic Max direct + provider flags

```zsh
claude                    # Anthropic Max (direct, no proxy)
claude -g                 # Gemini 3.8 Flash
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

`ccp` starts the proxy and sets `ANTHROPIC_BASE_URL`. Each session gets a unique ID for isolated model overrides and dumps.

> **Note:** `-p` is not used as a provider flag — it passes through to claude as `--print` (headless mode).

```zsh
ccp                       # default model (interactive)
ccp -g                    # gemini
ccp -ds                   # DeepSeek V4.1 Flash via OpenRouter
ccp -d                    # DeepSeek Flash via DeepSeek API
ccp -gl                   # glm-5
ccp -k                    # kimi-k2.5
ccp -q                    # qwen3-coder-plus
ccp -m                    # MiniMax-M2.5
ccp -o                    # gpt-5.4
ccp -p "prompt"           # headless (--print) via proxy

cccp                      # ccp + --continue + --dangerously-skip-permissions
cccp -gl                  # glm + continue + yolo
```

### Session Management

Each `ccp` session gets a unique ID. The proxy is shared (single process), but model overrides and dumps are per-session.

```zsh
# Inside a Claude Code session:
/ccp:use gemini-3-flash   # switch model for THIS session only
/ccp:models                # list all available models

# From shell:
ccp sessions               # list all sessions with dump counts
ccp analyze <session-id>   # open session analysis in browser
```

## Secret Scrubbing

The proxy automatically redacts API keys and tokens from request bodies before forwarding to the model, and restores them in responses before returning to the client.

```
Request:  "my key is AIzaSy-abc123..."  →  "my key is {{GEMINI_API_KEY}}"  →  Gemini
Response: "use {{GEMINI_API_KEY}} here" →  "use AIzaSy-abc123... here"     →  Claude Code
```

This means the AI model never sees your real secrets, even when editing `.env` files or pasting keys in conversation.

### What gets registered automatically

At startup, the proxy registers secrets from three sources:

1. **Provider keys** — `api_key_env` values from each provider in `config.json`
2. **Auth files** — string tokens found in `auth_file` (e.g. `~/.codex/auth.json`)
3. **Env var scan** — all environment variables whose names end with `_KEY`, `_TOKEN`, `_SECRET`, `_PASSWORD`, or `_CREDENTIAL` (values shorter than 16 chars are skipped)

```
scrub: registered 40 secret(s)
```

### Add extra secrets

```bash
# Register additional env vars by name (comma-separated)
CC_PROXY_SCRUB_ENVS=MY_GITHUB_TOKEN,SLACK_WEBHOOK ccp -g
```

### Placeholder format

Each secret is replaced with `{{ENV_VAR_NAME}}`. The placeholder is stable across the request/response round-trip, so the model can reference it naturally in generated code.

## Request Dump & Analysis

Capture all API request/response traffic for debugging and analysis.

### Enable

```bash
CC_PROXY_DUMP=1 ccp -g
```

Dumps are saved to `~/.ccp/sessions/{session-id}/dumps/` as timestamped JSON pairs (`*-req.json` + `*-res.json`). An HTML viewer (`message.html`) is auto-generated after each response.

### Analyze

```bash
# Auto-generated during session (if CC_PROXY_DUMP=1):
open ~/.ccp/sessions/<id>/message.html

# Manual generation:
ccp analyze <session-id>

# Or directly:
claude-code-proxy --analyze <session-id>
```

The HTML viewer shows:
- Session timeline with request sizes
- System prompt / tools / messages breakdown (pie chart)
- Per-request detail with collapsible content blocks
- Response token usage and rate limit visualization
- Side-by-side request comparison

### Auto-Cleanup

Old sessions are automatically removed. Default retention: 7 days.

| Env var | Default | Description |
|---------|---------|-------------|
| `CC_PROXY_DUMP` | `0` | Set to `1` to enable dump capture |
| `CCP_DUMP_RETENTION_DAYS` | `7` | Days to keep old sessions |

## Context Caching

### Gemini — explicit `cachedContents` API

Conversation history is cached server-side. Requires >= 32K tokens (~50K chars).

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

OpenAI caches repeated prompt prefixes transparently (>= 1024 tokens). Cached token count is mapped to `cache_read_input_tokens` in the Anthropic response.

### OpenAI — OAuth (codex)

If `~/.codex/auth.json` exists (created by `@openai/codex`), the proxy uses its `access_token` automatically, with auto-refresh via the OpenAI OAuth endpoint. Falls back to `OPENAI_API_KEY` if refresh fails.

## Configuration

`~/.ccp/config.json` (or `providers.json` in source directory):

```json
[
  {
    "name": "gemini",
    "type": "gemini",
    "base_url": "https://generativelanguage.googleapis.com/v1beta",
    "api_key_env": "GEMINI_API_KEY",
    "models": ["gemini-3.8-flash"]
  },
  {
    "name": "openai",
    "type": "openai",
    "base_url": "https://api.openai.com",
    "api_key_env": "OPENAI_API_KEY",
    "auth_file": "~/.codex/auth.json",
    "models": ["gpt-5.4", "gpt-5.3-codex"]
  }
]
```

| Field | Description |
|-------|-------------|
| `type` | `gemini` \| `passthrough` \| `anthropic` \| `openai` |
| `api_key_env` | Env var name for the API key |
| `auth_file` | (OpenAI only) Path to codex OAuth file |
| `flags` | Short flag aliases (e.g., `{"g": "gemini-3.8-flash"}`) |

## Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `CCP_HOME` | `~/.ccp` | Home directory for all CCP data |
| `CC_PROXY_PORT` | `9099` | Proxy listen port |
| `CC_PROXY_DUMP` | `0` | Enable request/response dumping |
| `CCP_DUMP_RETENTION_DAYS` | `7` | Auto-cleanup retention period |
| `CC_MODEL` | `claude-sonnet-4-6` | Default model |
| `GEMINI_CACHE_TTL` | `3600` | Gemini cache TTL (seconds) |
| `GEMINI_CACHE_MIN_CHARS` | `50000` | Min chars for Gemini caching |
| `CC_PROXY_SCRUB_ENVS` | _(empty)_ | Comma-separated extra env var names to register for scrubbing |

## Files

| File | Description |
|------|-------------|
| `cmd/main.go` | Entry point — loads providers, starts HTTP server |
| `internal/ccp/home.go` | `~/.ccp/` home directory helpers |
| `internal/config/config.go` | Config loader (`~/.ccp/config.json` + fallback) |
| `internal/dump/dump.go` | Session-aware request/response capture |
| `internal/dump/analyze.go` | HTML viewer generator (Go port) |
| `internal/dump/cleanup.go` | Auto-cleanup goroutine |
| `internal/dump/template.html` | Embedded HTML template for viewer |
| `internal/provider/gemini.go` | Gemini translation + context caching |
| `internal/provider/openai.go` | OpenAI translation + streaming tool calls |
| `internal/provider/openai_auth.go` | OAuth token manager (codex auth) |
| `internal/provider/passthrough.go` | Passthrough for Anthropic-compatible APIs |
| `internal/router/router.go` | Model routing + session extraction |
| `internal/scrub/scrub.go` | Secret registry — scrub/restore API keys in request/response bodies |
| `providers.json` | Provider/model configuration (source copy) |
| `claude-code-proxy.sh` | Launcher — builds, starts proxy, runs claude |
| `proxy-alias.zsh` | Shell integration (`claude` + `ccp` + `cccp`) |
| `docs/cache-analysis.md` | Cache strategy comparison |
