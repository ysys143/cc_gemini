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

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
PROXY_PORT="${CC_PROXY_PORT:-9099}"
MODEL="${CC_MODEL:-gemini-3.1-pro-preview}"
BINARY="$SCRIPT_DIR/claude-code-proxy"
LOG="/tmp/claude-code-proxy.log"

# 소스보다 바이너리가 오래됐거나 없으면 빌드
_NEWEST_SRC=$(find "$SCRIPT_DIR/cmd" "$SCRIPT_DIR/internal" -name "*.go" -newer "$BINARY" 2>/dev/null | head -1)
if [[ ! -f "$BINARY" || -n "$_NEWEST_SRC" ]]; then
  echo "building claude-code-proxy..." >&2
  (cd "$SCRIPT_DIR" && go build -o "$BINARY" ./cmd/main.go) || { echo "build failed" >&2; exit 1; }
fi

# API 키 로드
set -a; source ~/.oh-my-zsh/custom/apikey.env 2>/dev/null; set +a

# python fcntl로 동시 시작 방지 (macOS/Linux 호환)
# - 이미 실행 중: 재활용, 종료 시 건드리지 않음
# - 직접 시작한 경우: 세션 종료 시 함께 종료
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

# Claude Code 실행
ANTHROPIC_BASE_URL="http://localhost:${PROXY_PORT}" \
ANTHROPIC_API_KEY="dummy" \
ANTHROPIC_MODEL="$MODEL" \
command claude "$@"
