#!/usr/bin/env bash
# claude-code-proxy: launcher invoked by the claude() shell function
#
# Called with CC_MODEL set to the resolved model name.
# Routes to local proxy (gemini/openai) or direct API (passthrough).
#
# Install once:
#   go run ./cmd/main.go --init
#   export PATH="$HOME/.ccp/bin:$PATH"  # add to ~/.zshrc

CCP_HOME="${CCP_HOME:-$HOME/.ccp}"
PROXY_PORT="${CC_PROXY_PORT:-9099}"
LOG_DIR="$CCP_HOME/logs"
LOG="$LOG_DIR/proxy.log"

# Binary: same location as shell function's _proxy (for --model-for / --info-for)
BINARY="${_CC_PROXY_DIR:-$HOME/Documents/GitHub/cc_gemini}/claude-code-proxy"
[[ ! -x "$BINARY" ]] && BINARY="$CCP_HOME/bin/ccp"

# Auto-rebuild binary if source is stale
SOURCE_DIR=""
[[ -f "$CCP_HOME/source" ]] && SOURCE_DIR="$(cat "$CCP_HOME/source")"
[[ -z "$SOURCE_DIR" || ! -d "$SOURCE_DIR/cmd" ]] && SOURCE_DIR="$(cd "$(dirname "$BINARY")" 2>/dev/null && pwd)"

if [[ -n "$SOURCE_DIR" && -d "$SOURCE_DIR/cmd" ]]; then
    _NEWEST_SRC=$(find "$SOURCE_DIR/cmd" "$SOURCE_DIR/internal" -name "*.go" -newer "$BINARY" 2>/dev/null | head -1)
    if [[ ! -f "$BINARY" || -n "$_NEWEST_SRC" ]]; then
        echo "building claude-code-proxy..." >&2
        _VERSION=$(cd "$SOURCE_DIR" && git describe --tags --always 2>/dev/null || echo "dev")
        _COMMIT=$(cd "$SOURCE_DIR" && git rev-parse --short HEAD 2>/dev/null || echo "unknown")
        (cd "$SOURCE_DIR" && go build -ldflags "-X main.Version=$_VERSION -X main.GitCommit=$_COMMIT" -o "$BINARY" ./cmd/main.go) \
            || { echo "build failed" >&2; exit 1; }
    fi
fi

# Load env file
_APIKEY_ENV="$HOME/.oh-my-zsh/custom/apikey.env"
[[ -f "$_APIKEY_ENV" ]] && { set -a; source "$_APIKEY_ENV"; set +a; }
_CCP_ENV="${CCP_ENV_FILE:-$CCP_HOME/.env}"
[[ -f "$_CCP_ENV" ]] && { set -a; source "$_CCP_ENV"; set +a; }

MODEL="${CC_MODEL:-}"

if [[ -z "$MODEL" ]]; then
    # No model set: run real claude directly (shouldn't normally reach here)
    command claude "$@"
    exit $?
fi

# Tell Claude Code to use its 1M context behavior for models that support it.
case "${MODEL%\[1m\]}" in
    gemini-3.8-flash|gemini-3.1-pro-preview|gemini-3.1-flash-lite-preview|gemini-3-flash-preview|qwen3-coder-plus|qwen3.5-plus|claude-opus-4-6|claude-sonnet-4-6|gpt-5.4|deepseek-flash|deepseek/deepseek-v4.1-flash)
        MODEL="${MODEL%\[1m\]}[1m]"
        ;;
esac
BASE_MODEL="${MODEL%\[1m\]}"

# Query provider info for this model
eval "$("$BINARY" --info-for "$BASE_MODEL" 2>/dev/null)"
# Sets: CCP_TYPE, CCP_BASE_URL, CCP_KEY_ENV

case "$CCP_TYPE" in
    gemini|openai)
        # Needs local proxy for Anthropic↔provider format translation
        SESSION_ID=$(uuidgen | tr '[:upper:]' '[:lower:]' | cut -c1-8)
        mkdir -p "$LOG_DIR" "$CCP_HOME/sessions/$SESSION_ID"
        echo "$BASE_MODEL" > "$CCP_HOME/sessions/$SESSION_ID/model"

        LOCKFILE="/tmp/claude-code-proxy-${PROXY_PORT}.lock"
        PROXY_PID=$(python3 - <<PYEOF
import fcntl, subprocess, time, urllib.request
lockfile = open("$LOCKFILE", "w")
fcntl.flock(lockfile, fcntl.LOCK_EX)
def healthy():
    try:
        urllib.request.urlopen("http://localhost:$PROXY_PORT/health", timeout=1)
        return True
    except: return False
if healthy():
    print("", end="")
else:
    proc = subprocess.Popen(["$BINARY"], stdout=open("$LOG", "a"), stderr=subprocess.STDOUT)
    for _ in range(20):
        time.sleep(0.3)
        if healthy(): break
    print(proc.pid, end="")
fcntl.flock(lockfile, fcntl.LOCK_UN)
PYEOF
)
        if [[ -n "$PROXY_PID" ]]; then
            echo "claude-code-proxy started (pid=$PROXY_PID) on :${PROXY_PORT}" >&2
            cleanup() { kill "$PROXY_PID" 2>/dev/null; }
            trap cleanup EXIT INT TERM
        else
            echo "claude-code-proxy already running on :${PROXY_PORT}" >&2
        fi
        echo "session: $SESSION_ID  model: $MODEL" >&2

        ANTHROPIC_BASE_URL="http://localhost:${PROXY_PORT}" \
        ANTHROPIC_API_KEY="sk-ant-api03-ccp-${SESSION_ID}-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" \
        ANTHROPIC_MODEL="$MODEL" \
        CCP_SESSION="$SESSION_ID" \
        command claude "$@"
        ;;

    passthrough)
        # Direct: provider accepts Anthropic API format natively — no local proxy needed
        API_KEY="${!CCP_KEY_ENV}"
        if [[ -z "$API_KEY" ]]; then
            echo "error: $CCP_KEY_ENV not set" >&2; exit 1
        fi
        echo "direct: model=$MODEL" >&2
        ANTHROPIC_BASE_URL="$CCP_BASE_URL" \
        ANTHROPIC_API_KEY="$API_KEY" \
        ANTHROPIC_MODEL="$MODEL" \
        command claude "$@"
        ;;

    *)
        # Anthropic or unknown: run real claude as-is
        ANTHROPIC_MODEL="$MODEL" command claude "$@"
        ;;
esac
