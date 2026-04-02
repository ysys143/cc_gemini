#!/usr/bin/env bash
# claude wrapper: starts proxy, resolves model flags, calls real claude
#
# Install once:
#   ./claude-code-proxy.sh --init   (or: claude-code-proxy --init)
#   echo 'export PATH="$HOME/.ccp/bin:$PATH"' >> ~/.zshrc && source ~/.zshrc
#
# Usage:
#   claude              # default (CC_MODEL or claude-sonnet-4-6)
#   claude -g           # gemini-3.1-pro-preview
#   claude -o           # gpt-5.4
#   claude -k           # kimi-k2.5
#   claude -gl          # glm-5
#   claude -q           # qwen3.5-coder
#   (all flags defined in ~/.ccp/config.json providers[].flags)

CCP_HOME="${CCP_HOME:-$HOME/.ccp}"
PROXY_PORT="${CC_PROXY_PORT:-9099}"
BINARY="$CCP_HOME/bin/claude-code-proxy"
LOG_DIR="$CCP_HOME/logs"
LOG="$LOG_DIR/proxy.log"

# Find real claude: skip this wrapper's own directory
SELF_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REAL_CLAUDE=""
while IFS= read -r dir; do
    [[ "$dir" == "$SELF_DIR" ]] && continue
    [[ -x "$dir/claude" ]] && REAL_CLAUDE="$dir/claude" && break
done < <(echo "$PATH" | tr ':' '\n')

if [[ -z "$REAL_CLAUDE" ]]; then
    echo "error: could not find real claude binary. Is Claude Code installed?" >&2
    exit 1
fi

# Auto-build binary if source is stale
SOURCE_DIR=""
[[ -f "$CCP_HOME/source" ]] && SOURCE_DIR="$(cat "$CCP_HOME/source")"
if [[ -z "$SOURCE_DIR" || ! -d "$SOURCE_DIR" ]]; then
    SOURCE_DIR="$(cd "$SELF_DIR" && pwd)"
fi

if [[ -d "$SOURCE_DIR/cmd" ]]; then
    _NEWEST_SRC=$(find "$SOURCE_DIR/cmd" "$SOURCE_DIR/internal" -name "*.go" -newer "$BINARY" 2>/dev/null | head -1)
    if [[ ! -f "$BINARY" || -n "$_NEWEST_SRC" ]]; then
        echo "building claude-code-proxy..." >&2
        mkdir -p "$CCP_HOME/bin"
        _VERSION=$(cd "$SOURCE_DIR" && git describe --tags --always 2>/dev/null || echo "dev")
        _COMMIT=$(cd "$SOURCE_DIR" && git rev-parse --short HEAD 2>/dev/null || echo "unknown")
        (cd "$SOURCE_DIR" && go build -ldflags "-X main.Version=$_VERSION -X main.GitCommit=$_COMMIT" -o "$BINARY" ./cmd/main.go) || { echo "build failed" >&2; exit 1; }
    fi
fi

# Load env file
_CCP_ENV="${CCP_ENV_FILE:-$CCP_HOME/.env}"
[[ -f "$_CCP_ENV" ]] && { set -a; source "$_CCP_ENV"; set +a; }

# Parse model flags: strip known short flags (-g, -o, -k, etc.), pass rest through
MODEL="${CC_MODEL:-}"
PASS_ARGS=()
for arg in "$@"; do
    if [[ "$arg" =~ ^-[a-zA-Z][a-zA-Z0-9]*$ ]]; then
        flag="${arg#-}"
        resolved=$("$BINARY" --model-for "$flag" 2>/dev/null)
        if [[ -n "$resolved" ]]; then
            MODEL="$resolved"
            continue
        fi
    fi
    PASS_ARGS+=("$arg")
done
MODEL="${MODEL:-claude-sonnet-4-6}"

# Session ID
SESSION_ID=$(uuidgen | tr '[:upper:]' '[:lower:]' | cut -c1-8)

# Start proxy (with lock to prevent race on concurrent launches)
mkdir -p "$LOG_DIR"
LOCKFILE="/tmp/claude-code-proxy-${PROXY_PORT}.lock"
PROXY_PID=$(python3 - <<PYEOF
import fcntl, subprocess, time, urllib.request

lockfile = open("$LOCKFILE", "w")
fcntl.flock(lockfile, fcntl.LOCK_EX)

def healthy():
    try:
        urllib.request.urlopen("http://localhost:$PROXY_PORT/health", timeout=1)
        return True
    except:
        return False

if healthy():
    print("", end="")
else:
    proc = subprocess.Popen(
        ["$BINARY"],
        stdout=open("$LOG", "a"),
        stderr=subprocess.STDOUT,
    )
    for _ in range(20):
        time.sleep(0.3)
        if healthy():
            break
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

# Write session model file for proxy routing
SESSION_DIR="$CCP_HOME/sessions/$SESSION_ID"
mkdir -p "$SESSION_DIR"
echo "$MODEL" > "$SESSION_DIR/model"

# Launch real claude with proxy env
ANTHROPIC_BASE_URL="http://localhost:${PROXY_PORT}" \
ANTHROPIC_API_KEY="sk-ant-api03-ccp-${SESSION_ID}-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" \
ANTHROPIC_MODEL="$MODEL" \
CCP_SESSION="$SESSION_ID" \
"$REAL_CLAUDE" "${PASS_ARGS[@]}"
