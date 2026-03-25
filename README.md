# cc-gemini

Anthropic Messages API -> Gemini API proxy for using Claude Code with Google Gemini models.

## How it works

```
Claude Code -> Anthropic Messages API -> proxy.py -> Gemini API
```

`proxy.py` translates requests/responses between the two formats, including:
- Message role mapping (`assistant` <-> `model`)
- Content block conversion (text, image, tool_use, tool_result)
- Tool schema sanitization for Gemini compatibility
- `thoughtSignature` preservation for Gemini thinking models
- Streaming SSE format translation
- System prompt injection for coding-focused behavior
- **Gemini Context Caching**: system instruction + conversation history cached server-side via `cachedContents` API (~90% token reduction for long sessions)

## Setup

```bash
# .env
GEMINI_API_KEY=your_key_here
```

## Usage

### Direct

```bash
./cc-gemini.sh                        # interactive (default model)
./cc-gemini.sh -p "your prompt"       # headless / print mode
GEMINI_MODEL=gemini-3-flash-preview ./cc-gemini.sh
GEMINI_PROXY_PORT=9099 ./cc-gemini.sh
```

All arguments are forwarded to `claude`. Script config uses env vars only.

### Via aliases.zsh (recommended)

Add to `~/.oh-my-zsh/custom/aliases.zsh`:

```zsh
claude-gemini() {
  /path/to/cc_gemini/cc-gemini.sh "$@"
}
```

Then extend your `claude()` wrapper to support a `-gem` / `-G` flag:

```zsh
claude() {
  local args=()
  local use_gemini=false

  for arg in "$@"; do
    if [[ "$arg" == "-gem" || "$arg" == "-gemini" || "$arg" == "-gg" ]]; then
      use_gemini=true
    elif [[ "$arg" =~ ^-[yG]+$ ]]; then
      [[ "$arg" == *G* ]] && use_gemini=true
      [[ "$arg" == *y* ]] && args+=("--dangerously-skip-permissions")
    else
      args+=("$arg")
    fi
  done

  if $use_gemini; then
    claude-gemini "${args[@]}"
  else
    command claude "${args[@]}"
  fi
}
```

**Invocation examples:**

```bash
claude -gem                    # interactive via Gemini
claude -G                      # short flag
claude -gg                     # alias
claude -G -p "explain this"    # headless via Gemini
claude -Gy                     # Gemini + skip permissions (yolo)
```

## Context Caching

The proxy automatically caches the system prompt and previous conversation turns using the Gemini `cachedContents` API.

```
Turn 2+:  messages[:N-1]  ->  CachedContent (system + history)
          messages[N-1]   ->  fresh (current user message)
          tools           ->  always in request body (not cached)
```

Cache is keyed by SHA256(model + system + history). Hits are logged:

```
ctx_cache created: cachedContents/xxx  turns=4  ~82340 chars
ctx_cache hit: cachedContents/xxx
cache savings: 45230/47100 tokens cached (96%)
```

Configure via env vars:

| Variable | Default | Description |
|----------|---------|-------------|
| `GEMINI_CACHE_TTL` | `3600` | Cache TTL in seconds |
| `GEMINI_CACHE_MIN_CHARS` | `50000` | Min content size before caching (~32K tokens) |

## Available models

| Model | Description |
|-------|-------------|
| `gemini-3.1-pro-preview` | Most capable (default) |
| `gemini-3.1-flash-lite-preview` | Lightweight |
| `gemini-3-flash-preview` | Fast |

Switch models mid-session with `/model <name>`.

## Files

| File | Description |
|------|-------------|
| `proxy.py` | FastAPI proxy server (port 9099) |
| `cc-gemini.sh` | Launcher script — starts proxy, forwards all args to `claude` |
| `start.sh` | Run proxy standalone |
| `.env` | `GEMINI_API_KEY` |
