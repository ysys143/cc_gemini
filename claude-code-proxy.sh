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

# 바이너리 없으면 빌드
if [[ ! -f "$BINARY" ]]; then
  echo "building claude-code-proxy..." >&2
  go build -o "$BINARY" "$SCRIPT_DIR/cmd/main.go" || { echo "build failed" >&2; exit 1; }
fi

# API 키 로드
set -a; source ~/.oh-my-zsh/custom/apikey.env 2>/dev/null; set +a

# python fcntl로 동시 시작 방지 (macOS/Linux 호환)
LOCKFILE="/tmp/claude-code-proxy-${PROXY_PORT}.lock"
python3 - <<PYEOF
import fcntl, os, subprocess, time, sys

lockfile = open("$LOCKFILE", "w")
fcntl.flock(lockfile, fcntl.LOCK_EX)

import urllib.request
def healthy():
    try:
        urllib.request.urlopen("http://localhost:$PROXY_PORT/health", timeout=1)
        return True
    except:
        return False

if healthy():
    print("claude-code-proxy already running on :$PROXY_PORT", file=sys.stderr)
else:
    subprocess.Popen(
        ["$BINARY"],
        stdout=open("$LOG", "a"),
        stderr=subprocess.STDOUT,
        start_new_session=True,
    )
    for _ in range(20):
        time.sleep(0.3)
        if healthy():
            break
    print("claude-code-proxy started on :$PROXY_PORT", file=sys.stderr)

fcntl.flock(lockfile, fcntl.LOCK_UN)
PYEOF

# Claude Code 실행
ANTHROPIC_BASE_URL="http://localhost:${PROXY_PORT}" \
ANTHROPIC_API_KEY="dummy" \
ANTHROPIC_MODEL="$MODEL" \
command claude "$@"
