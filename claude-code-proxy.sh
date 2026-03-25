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

# flock으로 동시 시작 방지 — lock 안에서 포트 재확인 후 기동
LOCKFILE="/tmp/claude-code-proxy-${PROXY_PORT}.lock"
(
  flock 200
  if curl -sf "http://localhost:${PROXY_PORT}/health" > /dev/null 2>&1; then
    echo "claude-code-proxy already running on :${PROXY_PORT}" >&2
  else
    nohup "$BINARY" >> "$LOG" 2>&1 &
    disown
    for i in {1..20}; do
      sleep 0.3
      curl -sf "http://localhost:${PROXY_PORT}/health" > /dev/null && break
    done
    echo "claude-code-proxy started on :${PROXY_PORT}" >&2
  fi
) 200>"$LOCKFILE"

# Claude Code 실행
ANTHROPIC_BASE_URL="http://localhost:${PROXY_PORT}" \
ANTHROPIC_API_KEY="dummy" \
ANTHROPIC_MODEL="$MODEL" \
command claude "$@"
