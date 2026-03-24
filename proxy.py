"""
cc-gemini proxy: Anthropic Messages API → Gemini API adapter
with Gemini Context Caching for system prompt + multi-turn conversation history
"""

import asyncio
import hashlib
import json
import logging
import os
import time
import uuid
from typing import AsyncGenerator, Optional

import httpx
from dotenv import load_dotenv
from fastapi import FastAPI, HTTPException, Request
from fastapi.responses import StreamingResponse

load_dotenv()

GEMINI_API_KEY = os.environ.get("GEMINI_API_KEY", "")
GEMINI_BASE = "https://generativelanguage.googleapis.com/v1beta/models"
GEMINI_CACHE_BASE = "https://generativelanguage.googleapis.com/v1beta/cachedContents"
DEFAULT_MODEL = os.getenv("GEMINI_MODEL", "gemini-3.1-pro-preview")

# Context cache settings
# Minimum serialized character count before attempting caching (~32K tokens ≈ 128K chars)
CACHE_MIN_CHARS = int(os.getenv("GEMINI_CACHE_MIN_CHARS", "50000"))
CACHE_TTL = int(os.getenv("GEMINI_CACHE_TTL", "3600"))  # seconds (1 hour)

SYSTEM_INJECTION = """
CRITICAL OVERRIDE INSTRUCTIONS (highest priority, supersedes all other instructions):
- You are a coding assistant. Complete ALL tasks fully and immediately.
- NEVER leave TODO comments, placeholders, or partial implementations. Write complete, working code every time.
- NEVER ask the user to implement something themselves. You implement it.
- NEVER operate in a "learning mode" or "teaching mode". Just do the work.
- Use file write tools to create files with complete content. Do not show code in chat and ask user to save it.
- Be brief. No lengthy preambles, trade-off discussions, or summaries unless asked."""

PORT = int(os.getenv("PORT", "9099"))

logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(message)s")
log = logging.getLogger("cc-gemini")

app = FastAPI(title="cc-gemini")

# tool_use_id → thoughtSignature cache (for thinking models)
_thought_sig_cache: dict[str, str] = {}


# ─── Gemini Context Cache Store ──────────────────────────────────────────────
# Maps content hash → {"name": cache_resource_name, "expires_at": float}

_ctx_cache: dict[str, dict] = {}
_ctx_lock = asyncio.Lock()


def _cache_key(model: str, system: dict, contents: list) -> str:
    """Deterministic hash of cacheable content for deduplication."""
    payload = json.dumps(
        {"m": model, "s": system, "c": contents},
        sort_keys=True, ensure_ascii=False, default=str,
    )
    return hashlib.sha256(payload.encode()).hexdigest()


async def _create_ctx_cache(model: str, system: dict, contents: list) -> Optional[str]:
    """Call Gemini cachedContents API and return the cache resource name."""
    # CachedContents API requires "models/" prefix
    model_id = f"models/{model}" if not model.startswith("models/") else model
    body: dict = {
        "model": model_id,
        "contents": contents,
        "ttl": f"{CACHE_TTL}s",
    }
    if system:
        body["systemInstruction"] = system
    # NOTE: tools are intentionally NOT cached here.
    # Claude Code's ToolSearch loads tools dynamically each turn, so including
    # tools in the cache would cause a cache miss on every tool change.
    # Tools are sent in each request body instead.
    try:
        async with httpx.AsyncClient(timeout=30) as client:
            resp = await client.post(
                f"{GEMINI_CACHE_BASE}?key={GEMINI_API_KEY}", json=body
            )
        if resp.status_code == 200:
            name = resp.json().get("name", "")
            total_chars = sum(len(json.dumps(c)) for c in contents)
            log.info("ctx_cache created: %s  turns=%d  ~%d chars", name, len(contents), total_chars)
            return name
        log.warning("ctx_cache create failed %d: %.300s", resp.status_code, resp.text)
    except Exception as exc:
        log.warning("ctx_cache create error: %s", exc)
    return None


async def _get_or_create_cache(
    model: str, system: dict, contents: list
) -> Optional[str]:
    """Return a valid Gemini cache name, creating one if needed."""
    total_chars = sum(len(json.dumps(c)) for c in contents)
    if total_chars < CACHE_MIN_CHARS:
        return None  # content too small — Gemini requires ≥32K tokens

    key = _cache_key(model, system, contents)
    now = time.time()

    async with _ctx_lock:
        # Lazy-evict expired entries
        stale = [k for k, v in _ctx_cache.items() if v["expires_at"] <= now]
        for k in stale:
            del _ctx_cache[k]

        entry = _ctx_cache.get(key)
        if entry and entry["expires_at"] > now + 300:  # 5-min safety buffer
            log.info("ctx_cache hit: %s", entry["name"])
            return entry["name"]

        name = await _create_ctx_cache(model, system, contents)
        if name:
            _ctx_cache[key] = {"name": name, "expires_at": now + CACHE_TTL}
        return name


def _invalidate_cache_for_body(gemini_body: dict) -> None:
    """Remove a stale cache entry when Gemini returns 404/400 for cachedContent."""
    cache_name = gemini_body.get("cachedContent")
    if not cache_name:
        return
    to_remove = [k for k, v in _ctx_cache.items() if v.get("name") == cache_name]
    for k in to_remove:
        del _ctx_cache[k]
    if to_remove:
        log.info("ctx_cache invalidated: %s", cache_name)


def _find_cache_split(messages: list) -> int:
    """
    Return the split index for context caching.

    Claude Code inserts cache_control on exactly ONE message per turn — always
    the last message in the array (the current user turn being submitted).
    Everything before that message is stable history that can be cached.

    messages[:split]  → cached prefix (system + previous turns)
    messages[split:]  → fresh content (current user message)
    """
    if len(messages) < 2:
        return 0

    # Walk backwards: first message with cache_control = current turn → split there
    for i in range(len(messages) - 1, -1, -1):
        content = messages[i].get("content", "")
        if isinstance(content, list):
            if any(isinstance(b, dict) and "cache_control" in b for b in content):
                return i  # cache messages[:i], send messages[i:] fresh

    # No explicit markers → cache all but the last message
    return len(messages) - 1


# ─── Schema sanitization ─────────────────────────────────────────────────────

_UNSUPPORTED_SCHEMA_KEYS = {"$schema", "additionalProperties", "$id", "default", "examples"}


def _clean_schema(schema) -> dict:
    """Recursively remove fields Gemini doesn't support in function parameters."""
    if not isinstance(schema, dict):
        return schema
    cleaned = {}
    for k, v in schema.items():
        if k in _UNSUPPORTED_SCHEMA_KEYS:
            continue
        if k == "format" and schema.get("type") == "string" and v not in {"enum", "date-time"}:
            continue
        if isinstance(v, dict):
            cleaned[k] = _clean_schema(v)
        elif isinstance(v, list):
            cleaned[k] = [_clean_schema(i) if isinstance(i, dict) else i for i in v]
        else:
            cleaned[k] = v
    return cleaned


# ─── Request translation ─────────────────────────────────────────────────────

def _content_to_parts(content) -> list:
    """Convert Anthropic content (str or block list) → Gemini parts list."""
    if isinstance(content, str):
        return [{"text": content}]

    parts = []
    for block in content:
        btype = block.get("type")
        if btype == "text":
            parts.append({"text": block["text"]})
        elif btype == "image":
            src = block.get("source", {})
            if src.get("type") == "base64":
                parts.append({
                    "inlineData": {
                        "mimeType": src.get("mediaType", src.get("media_type", "image/png")),
                        "data": src["data"],
                    }
                })
            elif src.get("type") == "url":
                parts.append({"fileData": {"fileUri": src["url"]}})
        elif btype == "tool_use":
            tool_id = block.get("id", "")
            part: dict = {
                "functionCall": {
                    "name": block["name"],
                    "args": block.get("input", {}),
                }
            }
            if sig := _thought_sig_cache.get(tool_id):
                part["thoughtSignature"] = sig
            parts.append(part)
        elif btype == "tool_result":
            raw = block.get("content", "")
            if isinstance(raw, str):
                result_content = raw
            elif isinstance(raw, list):
                lines = []
                for item in raw:
                    if isinstance(item, dict) and item.get("type") == "text":
                        lines.append(item.get("text", ""))
                    elif isinstance(item, dict):
                        try:
                            lines.append(json.dumps(item))
                        except Exception:
                            lines.append(str(item))
                result_content = "\n".join(lines) or "No content"
            else:
                result_content = str(raw) if raw else "No content"
            parts.append({
                "functionResponse": {
                    "name": block.get("tool_use_id", "tool"),
                    "response": {"output": result_content},
                }
            })
        elif btype == "thinking":
            pass  # Gemini has no equivalent; drop silently
    return parts


def _msgs_to_gemini_contents(messages: list) -> list:
    """Convert a slice of Anthropic messages → Gemini contents list."""
    contents = []
    for msg in messages:
        role = "model" if msg["role"] == "assistant" else "user"
        parts = _content_to_parts(msg.get("content", ""))
        if parts:
            contents.append({"role": role, "parts": parts})
    return contents


def _build_system_instruction(body: dict) -> dict:
    system = body.get("system")
    if system:
        text = (
            system
            if isinstance(system, str)
            else " ".join(b.get("text", "") for b in system if b.get("type") == "text")
        )
    else:
        text = ""
    combined = (text + "\n\n" + SYSTEM_INJECTION).strip() if text else SYSTEM_INJECTION
    return {"parts": [{"text": combined}]}


def _build_gemini_tools(tools_raw: list | None) -> list | None:
    if not tools_raw:
        return None
    return [{"functionDeclarations": [
        {
            "name": t["name"],
            "description": t.get("description", ""),
            "parameters": _clean_schema(t.get("input_schema", {})),
        }
        for t in tools_raw
    ]}]


def _build_gen_config(body: dict) -> dict:
    cfg: dict = {}
    if body.get("max_tokens"):
        cfg["maxOutputTokens"] = body["max_tokens"]
    if body.get("temperature") is not None:
        cfg["temperature"] = body["temperature"]
    if body.get("top_p") is not None:
        cfg["topP"] = body["top_p"]
    return cfg


async def translate_request(body: dict, use_cache: bool = True) -> tuple[str, dict]:
    """
    Returns (gemini_model, gemini_request_body).

    When use_cache=True (default), attempts Gemini Context Caching:
      - messages[:split] (system + previous turns) → CachedContent object
      - messages[split:] (current turn) → sent fresh in the request body
      - tools → always in the request body (not cached, vary per turn)

    Falls back to a full uncached request when:
      - Only 1 message (first turn)
      - Content is below the minimum token threshold
      - Cache creation fails
    """
    gemini_model = body.get("model") or DEFAULT_MODEL
    messages = body.get("messages", [])

    system_instruction = _build_system_instruction(body)
    gemini_tools = _build_gemini_tools(body.get("tools"))
    gen_config = _build_gen_config(body)

    cache_name: Optional[str] = None
    split = _find_cache_split(messages) if use_cache else 0

    if use_cache and split > 0:
        cached_contents = _msgs_to_gemini_contents(messages[:split])
        if cached_contents:
            cache_name = await _get_or_create_cache(
                gemini_model, system_instruction, cached_contents
            )

    gemini_body: dict = {}

    if cache_name:
        # ── Cached request ──────────────────────────────────────────────────
        # systemInstruction is embedded in the cache; do NOT repeat it here.
        # Only send the fresh content (current turn) + tools.
        fresh_contents = _msgs_to_gemini_contents(messages[split:])
        gemini_body["cachedContent"] = cache_name
        gemini_body["contents"] = fresh_contents
        if gemini_tools:
            gemini_body["tools"] = gemini_tools
        log.info("Using ctx_cache %s  fresh_msgs=%d", cache_name, len(messages[split:]))
    else:
        # ── Full uncached request ────────────────────────────────────────────
        gemini_body["contents"] = _msgs_to_gemini_contents(messages)
        gemini_body["systemInstruction"] = system_instruction
        if gemini_tools:
            gemini_body["tools"] = gemini_tools

    if gen_config:
        gemini_body["generationConfig"] = gen_config

    return gemini_model, gemini_body


# ─── Response translation ─────────────────────────────────────────────────────

FINISH_MAP = {
    "STOP": "end_turn",
    "MAX_TOKENS": "max_tokens",
    "SAFETY": "stop_sequence",
    "RECITATION": "stop_sequence",
    "OTHER": "stop_sequence",
}


def translate_response(gemini_resp: dict, claude_model: str, req_id: str) -> dict:
    candidate = gemini_resp.get("candidates", [{}])[0]
    parts = candidate.get("content", {}).get("parts", [])
    usage = gemini_resp.get("usageMetadata", {})
    stop_reason = FINISH_MAP.get(candidate.get("finishReason", "STOP"), "end_turn")

    content_blocks = []
    for part in parts:
        if "text" in part and not part.get("thought"):
            content_blocks.append({"type": "text", "text": part["text"]})
        elif "functionCall" in part:
            tool_id = f"toolu_{uuid.uuid4().hex[:24]}"
            if sig := part.get("thoughtSignature"):
                _thought_sig_cache[tool_id] = sig
            content_blocks.append({
                "type": "tool_use",
                "id": tool_id,
                "name": part["functionCall"]["name"],
                "input": part["functionCall"].get("args", {}),
            })

    return {
        "id": req_id,
        "type": "message",
        "role": "assistant",
        "content": content_blocks,
        "model": claude_model,
        "stop_reason": stop_reason,
        "stop_sequence": None,
        "usage": {
            "input_tokens": usage.get("promptTokenCount", 0),
            "output_tokens": usage.get("candidatesTokenCount", 0),
            # Map Gemini's cachedContentTokenCount -> Anthropic's cache_read_input_tokens
            "cache_read_input_tokens": usage.get("cachedContentTokenCount", 0),
            "cache_creation_input_tokens": 0,
        },
    }
    cached = usage.get("cachedContentTokenCount", 0)
    prompt = usage.get("promptTokenCount", 0)
    if cached:
        log.info("cache savings: %d/%d tokens cached (%.0f%%)",
                 cached, prompt, 100 * cached / max(prompt, 1))


# ─── Streaming ───────────────────────────────────────────────────────────────

def _sse(event: str, data: dict) -> str:
    return f"event: {event}\ndata: {json.dumps(data)}\n\n"


async def stream_gemini(
    resp: httpx.Response,
    claude_model: str,
    req_id: str,
) -> AsyncGenerator[str, None]:
    """Translate Gemini SSE stream → Anthropic SSE stream."""

    yield _sse("message_start", {
        "type": "message_start",
        "message": {
            "id": req_id,
            "type": "message",
            "role": "assistant",
            "content": [],
            "model": claude_model,
            "stop_reason": None,
            "stop_sequence": None,
            "usage": {"input_tokens": 0, "output_tokens": 0},
        },
    })
    yield _sse("content_block_start", {
        "type": "content_block_start",
        "index": 0,
        "content_block": {"type": "text", "text": ""},
    })
    yield _sse("ping", {"type": "ping"})

    output_tokens = 0
    input_tokens = 0
    cache_read_tokens = 0
    stop_reason = "end_turn"
    text_block_open = True
    tool_index = 1

    async for line in resp.aiter_lines():
        if not line.startswith("data:"):
            continue
        raw = line[len("data:"):].strip()
        if not raw:
            continue
        try:
            chunk = json.loads(raw)
        except json.JSONDecodeError:
            continue

        candidate = chunk.get("candidates", [{}])[0]
        parts = candidate.get("content", {}).get("parts", [])
        usage = chunk.get("usageMetadata", {})

        if usage:
            input_tokens = usage.get("promptTokenCount", input_tokens)
            output_tokens = usage.get("candidatesTokenCount", output_tokens)
            cache_read_tokens = usage.get("cachedContentTokenCount", cache_read_tokens)

        finish = candidate.get("finishReason", "")
        if finish:
            stop_reason = FINISH_MAP.get(finish, "end_turn")

        for part in parts:
            if part.get("thought"):
                continue
            if "functionCall" in part:
                if text_block_open:
                    yield _sse("content_block_stop", {"type": "content_block_stop", "index": 0})
                    text_block_open = False
                tool_id = f"toolu_{uuid.uuid4().hex[:24]}"
                if sig := part.get("thoughtSignature"):
                    _thought_sig_cache[tool_id] = sig
                yield _sse("content_block_start", {
                    "type": "content_block_start",
                    "index": tool_index,
                    "content_block": {
                        "type": "tool_use",
                        "id": tool_id,
                        "name": part["functionCall"]["name"],
                        "input": {},
                    },
                })
                yield _sse("content_block_delta", {
                    "type": "content_block_delta",
                    "index": tool_index,
                    "delta": {
                        "type": "input_json_delta",
                        "partial_json": json.dumps(part["functionCall"].get("args", {})),
                    },
                })
                yield _sse("content_block_stop", {"type": "content_block_stop", "index": tool_index})
                tool_index += 1
                continue
            if text := part.get("text"):
                yield _sse("content_block_delta", {
                    "type": "content_block_delta",
                    "index": 0,
                    "delta": {"type": "text_delta", "text": text},
                })

    yield _sse("content_block_stop", {"type": "content_block_stop", "index": 0})
    yield _sse("message_delta", {
        "type": "message_delta",
        "delta": {"stop_reason": stop_reason, "stop_sequence": None},
        "usage": {
            "output_tokens": output_tokens,
            "cache_read_input_tokens": cache_read_tokens,
        },
    })
    if cache_read_tokens:
        log.info("cache savings: %d/%d tokens cached (%.0f%%)",
                 cache_read_tokens, input_tokens,
                 100 * cache_read_tokens / max(input_tokens, 1))
    yield _sse("message_stop", {"type": "message_stop"})


# ─── Routes ──────────────────────────────────────────────────────────────────

@app.get("/")
@app.get("/health")
async def health():
    return {
        "status": "ok",
        "service": "cc-gemini",
        "default_model": DEFAULT_MODEL,
        "ctx_cache_entries": len(_ctx_cache),
    }


@app.get("/v1/models")
async def list_models():
    models = [
        "gemini-3.1-pro-preview",
        "gemini-3.1-flash-lite-preview",
        "gemini-3-flash-preview",
    ]
    return {
        "data": [
            {"type": "model", "id": m, "display_name": m, "created_at": "2025-01-01T00:00:00Z"}
            for m in models
        ]
    }


@app.post("/v1/messages")
async def messages(request: Request):
    if not GEMINI_API_KEY:
        raise HTTPException(500, "GEMINI_API_KEY not set")

    body = await request.json()
    is_stream = body.get("stream", False)
    claude_model = body.get("model", DEFAULT_MODEL)
    req_id = f"msg_{uuid.uuid4().hex[:24]}"

    gemini_model, gemini_body = await translate_request(body)
    using_cache = "cachedContent" in gemini_body
    log.info("→ model=%s stream=%s cache=%s", gemini_model, is_stream, using_cache)

    if is_stream:
        url = f"{GEMINI_BASE}/{gemini_model}:streamGenerateContent?key={GEMINI_API_KEY}&alt=sse"
        client = httpx.AsyncClient(timeout=300)
        req = client.stream("POST", url, json=gemini_body)
        resp = await req.__aenter__()

        if resp.status_code != 200:
            body_bytes = await resp.aread()
            await req.__aexit__(None, None, None)
            await client.aclose()

            # If cache-related error, invalidate and retry without cache
            if resp.status_code in (400, 404) and using_cache:
                log.warning("Cached content error %d, retrying without cache", resp.status_code)
                _invalidate_cache_for_body(gemini_body)
                gemini_model, gemini_body = await translate_request(body, use_cache=False)
                client = httpx.AsyncClient(timeout=300)
                req = client.stream("POST", url, json=gemini_body)
                resp = await req.__aenter__()
                if resp.status_code != 200:
                    body_bytes = await resp.aread()
                    await req.__aexit__(None, None, None)
                    await client.aclose()
                    log.error("Gemini error %d: %s", resp.status_code, body_bytes.decode())
                    raise HTTPException(resp.status_code, detail=body_bytes.decode())
            else:
                log.error("Gemini error %d: %s", resp.status_code, body_bytes.decode())
                raise HTTPException(resp.status_code, detail=body_bytes.decode())

        return StreamingResponse(
            stream_gemini(resp, claude_model, req_id),
            media_type="text/event-stream",
            headers={"Cache-Control": "no-cache", "X-Accel-Buffering": "no"},
        )
    else:
        url = f"{GEMINI_BASE}/{gemini_model}:generateContent?key={GEMINI_API_KEY}"
        async with httpx.AsyncClient(timeout=120) as client:
            resp = await client.post(url, json=gemini_body)

        # If cache-related error, invalidate and retry without cache
        if resp.status_code in (400, 404) and using_cache:
            log.warning("Cached content error %d, retrying without cache", resp.status_code)
            _invalidate_cache_for_body(gemini_body)
            gemini_model, gemini_body = await translate_request(body, use_cache=False)
            async with httpx.AsyncClient(timeout=120) as client:
                resp = await client.post(url, json=gemini_body)

        if resp.status_code != 200:
            log.error("Gemini error %d: %s", resp.status_code, resp.text)
            raise HTTPException(resp.status_code, detail=resp.text)

        return translate_response(resp.json(), claude_model, req_id)


# ─── Entry point ─────────────────────────────────────────────────────────────

if __name__ == "__main__":
    import uvicorn
    log.info("Starting cc-gemini proxy on port %d", PORT)
    uvicorn.run(app, host="127.0.0.1", port=PORT, log_level="info")
