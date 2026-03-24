# cc-gemini

Anthropic Messages API → Gemini API proxy for using Claude Code with Google Gemini models.

## How it works

```
Claude Code → Anthropic Messages API → proxy.py → Gemini API
```

`proxy.py` translates requests/responses between the two formats, including:
- Message role mapping (`assistant` ↔ `model`)
- Content block conversion (text, image, tool_use, tool_result)
- Tool schema sanitization for Gemini compatibility
- `thoughtSignature` preservation for Gemini thinking models
- Streaming SSE format translation
- System prompt injection for coding-focused behavior

## Setup

```bash
# .env
GEMINI_API_KEY=your_key_here
```

## Usage

```bash
./cc-gemini.sh                              # default model (gemini-3.1-pro-preview)
./cc-gemini.sh -m gemini-3-flash-preview    # specify model
```

The proxy starts automatically when the script runs and shuts down when you exit.

Switch models mid-session with `/model <name>`.

## Available models

| Model | Description |
|-------|-------------|
| `gemini-3.1-pro-preview` | Most capable (default) |
| `gemini-3.1-flash-lite-preview` | Lightweight |
| `gemini-3-flash-preview` | Fast |

## Files

| File | Description |
|------|-------------|
| `proxy.py` | FastAPI proxy server (port 9099) |
| `cc-gemini.sh` | Launcher script |
| `start.sh` | Run proxy standalone |
| `.env` | `GEMINI_API_KEY` |
