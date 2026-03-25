#!/bin/zsh
# aliases.zsh — claude-code-proxy shell integration
#
# Installation:
#   source /path/to/cc_gemini/aliases.zsh   # add to ~/.zshrc or ~/.oh-my-zsh/custom/aliases.zsh
#
# Usage:
#   claude          → Anthropic Max (direct)
#   claude -g       → Gemini via proxy
#   claude -gl      → GLM via proxy
#   claude -k       → Kimi via proxy
#   claude -q       → Qwen via proxy
#   claude -m       → MiniMax via proxy
#   ccp             → proxy (gemini default), /model to switch
#   ccp -gl         → proxy with glm-5
#   ccp -o          → proxy with gpt-4o

# ── Path to proxy script ──────────────────────────────────────────────────────
_CC_PROXY_DIR="${CC_PROXY_DIR:-$HOME/Documents/GitHub/cc_gemini}"

claude-code-proxy() {
  "$_CC_PROXY_DIR/claude-code-proxy.sh" "$@"
}

# ── claude: Anthropic Max direct + proxy provider flags ───────────────────────
# Flags:
#   -g / -gem / -gemini   Google Gemini
#   -gl / -glm            GLM (z.ai)
#   -k / -kimi            Kimi (Alibaba)
#   -q / -qwen            Qwen3 Coder Plus
#   -m / -minimax / -mnx  MiniMax M2.5
#   -alibaba              Kimi (default Alibaba model)
#   -y / --yolo           --dangerously-skip-permissions
#   -c                    --continue
#   -2 / -3               alternate config dir (~/.claude-2, ~/.claude-3)
claude() {
  local args=()
  local use_glm=false
  local use_alibaba=false
  local use_gemini=false
  local use_openai=false
  local alibaba_model=""
  local config_dir=""
  for arg in "$@"; do
    if [[ "$arg" == "--yolo" ]]; then
      args+=("--dangerously-skip-permissions")
    elif [[ "$arg" == "-gl" || "$arg" == "-glm" ]]; then
      use_glm=true
    elif [[ "$arg" == "-g" || "$arg" == "-gem" || "$arg" == "-gemini" || "$arg" == "-gg" ]]; then
      use_gemini=true
    elif [[ "$arg" == "-alibaba" ]]; then
      use_alibaba=true
      alibaba_model="${alibaba_model:-kimi-k2.5}"
    elif [[ "$arg" == "-qwen" || "$arg" == "-q" ]]; then
      use_alibaba=true
      alibaba_model="qwen3-coder-plus"
    elif [[ "$arg" == "-minimax" || "$arg" == "-mnx" ]]; then
      use_alibaba=true
      alibaba_model="MiniMax-M2.5"
    elif [[ "$arg" == "-kimi" || "$arg" == "-k" ]]; then
      use_alibaba=true
      alibaba_model="kimi-k2.5"
    elif [[ "$arg" == "-o" || "$arg" == "-openai" ]]; then
      use_openai=true
    elif [[ "$arg" =~ ^-[ycga123qmnkG]+$ ]]; then
      local flags="${arg#-}"
      for (( i=0; i<${#flags}; i++ )); do
        case "${flags:$i:1}" in
          y) args+=("--dangerously-skip-permissions") ;;
          c) args+=("--continue") ;;
          g) use_gemini=true ;;
          G) use_gemini=true ;;
          a) use_alibaba=true; alibaba_model="${alibaba_model:-kimi-k2.5}" ;;
          q) use_alibaba=true; alibaba_model="qwen3-coder-plus" ;;
          m) use_alibaba=true; alibaba_model="MiniMax-M2.5" ;;
          n) ;;
          k) use_alibaba=true; alibaba_model="kimi-k2.5" ;;
          1) ;;
          2) config_dir="$HOME/.claude-2" ;;
          3) config_dir="$HOME/.claude-3" ;;
        esac
      done
    else
      args+=("$arg")
    fi
  done

  local proxy_model=""
  if $use_gemini; then
    proxy_model="gemini-3.1-pro-preview"
  elif $use_alibaba; then
    proxy_model="${alibaba_model:-kimi-k2.5}"
  elif $use_glm; then
    proxy_model="glm-5"
  elif $use_openai; then
    proxy_model="gpt-5.4"
  fi

  if [[ -n "$proxy_model" ]]; then
    if [[ -n "$config_dir" ]]; then
      CLAUDE_CONFIG_DIR="$config_dir" CC_MODEL="$proxy_model" claude-code-proxy "${args[@]}"
    else
      CC_MODEL="$proxy_model" claude-code-proxy "${args[@]}"
    fi
  else
    # Direct Anthropic (Max subscription)
    local unset_flags=(-u ANTHROPIC_AUTH_TOKEN -u ANTHROPIC_MODEL -u ANTHROPIC_API_KEY)
    [[ -z "$CCTRACE_PROXY" ]] && unset_flags+=(-u ANTHROPIC_BASE_URL)
    if [[ -n "$config_dir" ]]; then
      CLAUDE_CONFIG_DIR="$config_dir" env "${unset_flags[@]}" command claude "${args[@]}"
    else
      env "${unset_flags[@]}" command claude "${args[@]}"
    fi
  fi
}

# ── ccp: claude-code-proxy direct entry point ─────────────────────────────────
# Starts proxy and sets ANTHROPIC_BASE_URL. /model inside the session shows
# all registered provider models (gemini, glm, alibaba, openai).
#
#   ccp              gemini default
#   ccp -g           gemini
#   ccp -gl          glm-5
#   ccp -k           kimi-k2.5
#   ccp -q           qwen3-coder-plus
#   ccp -m           MiniMax-M2.5
#   ccp -o           gpt-4o
ccp() {
  local model="${CC_MODEL:-claude-sonnet-4-6}"
  local args=()
  local cfg="${_CC_PROXY_DIR:-$HOME/Documents/GitHub/cc_gemini}/providers.json"

  _ccp_fuzzy_match() {
    python3 -c "
import json, sys
query = sys.argv[1].lower()
providers = json.load(open('$cfg'))
for p in providers:
    for m in p.get('models', []):
        if query in m.lower():
            print(m); sys.exit(0)
sys.exit(1)
" "$1"
  }

  # ── ccp init: install ~/.claude/commands/ccp.md ──────────────────────────
  if [[ "$1" == "init" ]]; then
    local cmd_dir="$HOME/.claude/commands/ccp"
    mkdir -p "$cmd_dir"
    local proxy_bin="${_CC_PROXY_DIR:-$HOME/Documents/GitHub/cc_gemini}/claude-code-proxy"
    cat > "$cmd_dir/models.md" << CMDEOF
Run this command and display the output as a markdown table with columns Model and Provider:

\`\`\`bash
$proxy_bin --models
\`\`\`
CMDEOF
    cat > "$cmd_dir/switch.md" << 'SWITCHEOF'
Tell the user to start a new session with the appropriate flag to switch the proxy model:

```
ccp           # claude-sonnet-4-6 (default, Max subscription)
ccp -g        # gemini-3.1-pro-preview
ccp -gl       # glm-5
ccp -k        # kimi-k2.5
ccp -q        # qwen3-coder-plus
ccp -m        # MiniMax-M2.5
ccp -o        # gpt-5.4 (OpenAI)
```

Model switching requires restarting the session because ANTHROPIC_MODEL is set at startup.
SWITCHEOF
    cat > "$cmd_dir/use.md" << USEEOF
Run this command to switch the active proxy model for the current session:

\`\`\`bash
$proxy_bin --set-model \$ARGUMENTS
\`\`\`

Then confirm: "Switched to model: \$ARGUMENTS"
USEEOF
    # remove legacy flat file if present
    rm -f "$HOME/.claude/commands/ccp.md"
    echo "[OK] /ccp:models, /ccp:switch, /ccp:use installed -> $cmd_dir/"
    return 0
  fi

  for arg in "$@"; do
    case "$arg" in
      -g|-gem|-gemini|-gg) model="gemini-3.1-pro-preview" ;;
      -gl|-glm)            model="glm-5" ;;
      -k|-kimi)            model="kimi-k2.5" ;;
      -q|-qwen)            model="qwen3-coder-plus" ;;
      -m|-minimax|-mnx)    model="MiniMax-M2.5" ;;
      -o|-openai)          model="gpt-5.4" ;;
      -*)                  args+=("$arg") ;;
      *)
        matched=$(_ccp_fuzzy_match "$arg" 2>/dev/null)
        if [[ -n "$matched" ]]; then
          model="$matched"
        else
          args+=("$arg")
        fi
        ;;
    esac
  done
  CC_MODEL="$model" claude-code-proxy "${args[@]}"
}

# ── cccp: ccp + --continue --dangerously-skip-permissions ────────────────────
# cccp "prompt"        → continue + yolo via proxy (gemini 기본)
# cccp -p "prompt"     → print mode
# cccp -gl "prompt"    → glm + continue + yolo
cccp() { ccp --continue --dangerously-skip-permissions "$@"; }

# ── cc-models: 선택 가능한 모델 목록 ─────────────────────────────────────────
# 프록시가 실행 중이어야 함 (ccp로 먼저 시작)
cc-models() {
  local cfg="${_CC_PROXY_DIR:-$HOME/Documents/GitHub/cc_gemini}/providers.json"
  python3 -c "
import json
providers = json.load(open('$cfg'))
for p in providers:
    for m in p.get('models', []):
        print(f\"  {m}  ({p['name']})\")
"
}

# ── cc-proxy-stop: 데몬 종료 ─────────────────────────────────────────────────
cc-proxy-stop() {
  pkill -f "claude-code-proxy$" && echo "claude-code-proxy stopped" || echo "not running"
}

# ── Legacy aliases ────────────────────────────────────────────────────────────
claude-gemini()  { CC_MODEL="gemini-3.1-pro-preview" claude-code-proxy "$@"; }
claude-glm()     { CC_MODEL="glm-5"                  claude-code-proxy "$@"; }
claude-alibaba() {
  local model="${1:-kimi-k2.5}"; shift 2>/dev/null || true
  CC_MODEL="$model" claude-code-proxy "$@"
}
