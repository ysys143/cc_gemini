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

# 이미 떠 있으면 재활용, 없으면 새로 시작
PROXY_PID=""
if curl -sf "http://localhost:${PROXY_PORT}/health" > /dev/null 2>&1; then
  echo "claude-code-proxy already running on :${PROXY_PORT}, reusing" >&2
else
  "$BINARY" >> "$LOG" 2>&1 &
  PROXY_PID=$!
  # 프록시 준비 대기
  for i in {1..20}; do
    sleep 0.3
    curl -sf "http://localhost:${PROXY_PORT}/health" > /dev/null && break
  done
fi

# 직접 시작한 경우에만 종료 시 프록시 함께 종료
cleanup() { [[ -n "$PROXY_PID" ]] && kill "$PROXY_PID" 2>/dev/null; }
trap cleanup EXIT INT TERM

# Claude Code 실행
ANTHROPIC_BASE_URL="http://localhost:${PROXY_PORT}" \
ANTHROPIC_API_KEY="dummy" \
ANTHROPIC_MODEL="$MODEL" \
command claude "$@"
