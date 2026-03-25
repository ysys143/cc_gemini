#!/usr/bin/env bash
# claude-code-proxy: 다중 provider 프록시 경유 Claude Code 실행
#
# Usage:
#   ./claude-code-proxy.sh                              # interactive, default model
#   CC_MODEL=glm-5 ./claude-code-proxy.sh              # GLM 모델 사용
#   CC_MODEL=kimi-k2.5 ./claude-code-proxy.sh -p "..."
#   CC_PROXY_PORT=9099 ./claude-code-proxy.sh
#
# 환경변수:
#   CC_MODEL        사용할 모델명 (providers.json에 정의된 것)
#   CC_PROXY_PORT   프록시 포트 (기본: 9099)

CCP_HOME="${CCP_HOME:-$HOME/.ccp}"
PROXY_PORT="${CC_PROXY_PORT:-9099}"
MODEL="${CC_MODEL:-claude-sonnet-4-6}"
BINARY="$CCP_HOME/bin/claude-code-proxy"
LOG_DIR="$CCP_HOME/logs"
LOG="$LOG_DIR/proxy.log"

# Ensure directories exist
mkdir -p "$LOG_DIR"

# 소스보다 바이너리가 오래됐거나 없으면 빌드
SOURCE_DIR=""
if [[ -f "$CCP_HOME/source" ]]; then
  SOURCE_DIR="$(cat "$CCP_HOME/source")"
fi

# Fallback: script directory (for pre-init usage)
if [[ -z "$SOURCE_DIR" || ! -d "$SOURCE_DIR" ]]; then
  SOURCE_DIR="$(cd "$(dirname "$0")" && pwd)"
fi

_NEWEST_SRC=$(find "$SOURCE_DIR/cmd" "$SOURCE_DIR/internal" -name "*.go" -newer "$BINARY" 2>/dev/null | head -1)
if [[ ! -f "$BINARY" || -n "$_NEWEST_SRC" ]]; then
  echo "building claude-code-proxy..." >&2
  mkdir -p "$CCP_HOME/bin"
  _VERSION=$(cd "$SOURCE_DIR" && git describe --tags --always 2>/dev/null || echo "dev")
  _COMMIT=$(cd "$SOURCE_DIR" && git rev-parse --short HEAD 2>/dev/null || echo "unknown")
  (cd "$SOURCE_DIR" && go build -ldflags "-X main.Version=$_VERSION -X main.GitCommit=$_COMMIT" -o "$BINARY" ./cmd/main.go) || { echo "build failed" >&2; exit 1; }
fi

# API 키 로드
# API 키 로드: CCP_ENV_FILE → ~/.ccp/env → 레거시 경로 순서
_CCP_ENV="${CCP_ENV_FILE:-$CCP_HOME/env}"
[[ -f "$_CCP_ENV" ]] || _CCP_ENV="$HOME/.oh-my-zsh/custom/apikey.env"
set -a; source "$_CCP_ENV" 2>/dev/null; set +a

# 세션 ID 생성
SESSION_ID=$(uuidgen | tr '[:upper:]' '[:lower:]' | cut -c1-8)

# python fcntl로 동시 시작 방지 (macOS/Linux 호환)
LOCKFILE="/tmp/claude-code-proxy-${PROXY_PORT}.lock"
PROXY_PID=""

PROXY_PID=$(python3 - <<PYEOF
import fcntl, subprocess, time, sys, urllib.request

lockfile = open("$LOCKFILE", "w")
fcntl.flock(lockfile, fcntl.LOCK_EX)

def healthy():
    try:
        urllib.request.urlopen("http://localhost:$PROXY_PORT/health", timeout=1)
        return True
    except:
        return False

if healthy():
    print("", end="")  # 재활용: PID 없음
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
    print(proc.pid, end="")  # 직접 시작: PID 반환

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

echo "session: $SESSION_ID" >&2

# Claude Code 실행 — API key에 세션 ID를 인코딩
ANTHROPIC_BASE_URL="http://localhost:${PROXY_PORT}" \
ANTHROPIC_API_KEY="ccp:${SESSION_ID}" \
ANTHROPIC_MODEL="$MODEL" \
CCP_SESSION="$SESSION_ID" \
command claude "$@"
