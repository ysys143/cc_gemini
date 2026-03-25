#!/usr/bin/env bash
# cc-gemini: Claude Code → Gemini proxy 경유 호출
#
# Usage:
#   ./cc-gemini.sh                        # interactive
#   ./cc-gemini.sh -p "prompt"            # headless (print mode)
#   GEMINI_MODEL=gemini-3-flash-preview ./cc-gemini.sh
#   GEMINI_PROXY_PORT=9099 ./cc-gemini.sh

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
PROXY_PORT="${GEMINI_PROXY_PORT:-9099}"
MODEL="${GEMINI_MODEL:-gemini-3.1-pro-preview}"
# 모든 인자는 그대로 claude에 전달됨
# 스크립트 설정은 환경변수로: GEMINI_PROXY_PORT, GEMINI_MODEL

# 이전 프록시 정리 후 시작
pkill -f "python proxy.py" 2>/dev/null; sleep 0.3
cd "$SCRIPT_DIR" && uv run python proxy.py >> /tmp/cc-gemini.log 2>&1 &
PROXY_PID=$!

# 프록시 준비 대기
for i in {1..20}; do
  sleep 0.5
  curl -sf "http://localhost:${PROXY_PORT}/health" > /dev/null && break
done

# 종료 시 프록시(uv→python 전체 트리) 함께 종료
cleanup() { pkill -P "$PROXY_PID" 2>/dev/null; kill "$PROXY_PID" 2>/dev/null; }
trap cleanup EXIT INT TERM

# Claude Code 실행
ANTHROPIC_BASE_URL="http://localhost:${PROXY_PORT}" \
ANTHROPIC_API_KEY="dummy" \
ANTHROPIC_MODEL="$MODEL" \
command claude "$@"
