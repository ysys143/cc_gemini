#!/bin/zsh
# aliases.zsh — claude-code-proxy shell integration
#
# Installation:
#   source /path/to/cc_gemini/proxy-alias.zsh   # add to ~/.zshrc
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
#   ccp -o          → proxy with gpt-5.4

# ── CCP Home ────────────────────────────────────────────────────────────────
CCP_HOME="${CCP_HOME:-$HOME/.ccp}"
_CCP_BIN="$CCP_HOME/bin/claude-code-proxy"

claude-code-proxy() {
  # Use source dir's launcher script
  local source_dir=""
  [[ -f "$CCP_HOME/source" ]] && source_dir="$(cat "$CCP_HOME/source")"
  if [[ -z "$source_dir" || ! -f "$source_dir/claude-code-proxy.sh" ]]; then
    echo "ccp not initialized. Run: ccp init" >&2
    return 1
  fi
  "$source_dir/claude-code-proxy.sh" "$@"
}

# ── claude: Anthropic Max direct + proxy provider flags ───────────────────
claude() {
  for arg in "$@"; do
    case "$arg" in
      --yolo) args+=("--dangerously-skip-permissions") ;;
      -2) config_dir="$HOME/.claude-2" ;;
      -3) config_dir="$HOME/.claude-3" ;;
      -y) args+=("--dangerously-skip-permissions") ;;
      -c) args+=("--continue") ;;
      -*)
        local resolved
        resolved=$("$_CCP_BIN" --model-for "${arg#-}" 2>/dev/null)
        if [[ -n "$resolved" ]]; then
          proxy_model="$resolved"
        else
          local flag="${arg#-}"
          for (( i=0; i<${#flag}; i++ )); do
            local ch="${flag:$i:1}"
            case "$ch" in
              y) args+=("--dangerously-skip-permissions") ;;
              c) args+=("--continue") ;;
              2) config_dir="$HOME/.claude-2" ;;
              3) config_dir="$HOME/.claude-3" ;;
              1|n) ;;
              *)
                local r
                r=$("$_CCP_BIN" --model-for "$ch" 2>/dev/null)
                [[ -n "$r" ]] && proxy_model="$r"
                ;;
            esac
          done
        fi
        ;;
      *) args+=("$arg") ;;
    esac
  done

  if [[ -n "$proxy_model" ]]; then
    if [[ -n "$config_dir" ]]; then
      CLAUDE_CONFIG_DIR="$config_dir" CC_MODEL="$proxy_model" claude-code-proxy "${args[@]}"
    else
      CC_MODEL="$proxy_model" claude-code-proxy "${args[@]}"
    fi
  else
    local unset_flags=(-u ANTHROPIC_AUTH_TOKEN -u ANTHROPIC_MODEL -u ANTHROPIC_API_KEY)
    [[ -z "$CCTRACE_PROXY" ]] && unset_flags+=(-u ANTHROPIC_BASE_URL)
    if [[ -n "$config_dir" ]]; then
      CLAUDE_CONFIG_DIR="$config_dir" env "${unset_flags[@]}" command claude "${args[@]}"
    else
      env "${unset_flags[@]}" command claude "${args[@]}"
    fi
  fi
}

# ── ccp: claude-code-proxy direct entry point ─────────────────────────────
ccp() {
  local model="${CC_MODEL:-claude-sonnet-4-6}"
  local args=()
  local cfg="$CCP_HOME/config.json"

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

  # ── ccp init ────────────────────────────────────────────────────────────
  if [[ "$1" == "init" ]]; then
    local source_dir="${2:-$(cd "$(dirname "${(%):-%x}")" && pwd)}"

    # Create ~/.ccp/ structure via Go binary (build first if needed)
    echo "initializing ~/.ccp/ ..."
    mkdir -p "$CCP_HOME/bin"
    (cd "$source_dir" && go build -o "$CCP_HOME/bin/claude-code-proxy" ./cmd/main.go) || {
      echo "build failed" >&2; return 1
    }
    "$_CCP_BIN" --init "$source_dir"

    # Copy .env.sample if .env doesn't exist
    if [[ ! -f "$CCP_HOME/.env" && -f "$source_dir/.env.sample" ]]; then
      cp "$source_dir/.env.sample" "$CCP_HOME/.env.sample"
      echo "  Fill in your API keys: $CCP_HOME/.env"
      echo "  Sample: $CCP_HOME/.env.sample"
    fi

    # Install Claude Code slash commands
    local cmd_dir="$HOME/.claude/commands/ccp"
    mkdir -p "$cmd_dir"

    cat > "$cmd_dir/models.md" << CMDEOF
Run this command and display the output as a markdown table with columns Model and Provider:

\`\`\`bash
$_CCP_BIN --models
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
$_CCP_BIN --set-model \$CCP_SESSION \$ARGUMENTS
\`\`\`

Then confirm: "Switched to model: \$ARGUMENTS (session: \$CCP_SESSION)"
USEEOF

    # remove legacy flat file if present
    rm -f "$HOME/.claude/commands/ccp.md"
    echo "[OK] ccp initialized:"
    echo "  home:     $CCP_HOME"
    echo "  binary:   $_CCP_BIN"
    echo "  config:   $CCP_HOME/config.json"
    echo "  commands: $cmd_dir/"
    return 0
  fi

  # ── ccp sessions: list sessions ─────────────────────────────────────────
  if [[ "$1" == "sessions" ]]; then
    local sessions_dir="$CCP_HOME/sessions"
    if [[ ! -d "$sessions_dir" ]]; then
      echo "no sessions found" >&2; return 1
    fi
    echo "Sessions in $sessions_dir:"
    for d in "$sessions_dir"/*/; do
      [[ -d "$d" ]] || continue
      local sid="$(basename "$d")"
      local dump_count=$(find "$d/dumps" -name '*-req.json' 2>/dev/null | wc -l | tr -d ' ')
      local has_html=$([[ -f "$d/message.html" ]] && echo "html" || echo "")
      local has_model=$([[ -f "$d/model" ]] && echo "model=$(cat "$d/model")" || echo "")
      echo "  $sid  dumps=$dump_count  $has_html  $has_model"
    done
    return 0
  fi

  # ── ccp analyze <session-id>: open session HTML ─────────────────────────
  if [[ "$1" == "analyze" ]]; then
    local sid="${2:-}"
    if [[ -z "$sid" ]]; then
      echo "usage: ccp analyze <session-id>" >&2; return 1
    fi
    local html="$CCP_HOME/sessions/$sid/message.html"
    if [[ ! -f "$html" ]]; then
      "$_CCP_BIN" --analyze "$sid" || return 1
      html="$CCP_HOME/sessions/$sid/message.html"
    fi
    open "$html" 2>/dev/null || echo "$html"
    return 0
  fi

  # ── Route model flags ──────────────────────────────────────────────────
  for arg in "$@"; do
    case "$arg" in
      -*)
        local resolved
        resolved=$("$_CCP_BIN" --model-for "${arg#-}" 2>/dev/null)
        if [[ -n "$resolved" ]]; then
          model="$resolved"
        else
          args+=("$arg")
        fi
        ;;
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

# ── cccp: ccp + --continue --dangerously-skip-permissions ────────────────
cccp() { ccp --continue --dangerously-skip-permissions "$@"; }

# ── cc-models: 선택 가능한 모델 목록 ─────────────────────────────────────
cc-models() {
  local cfg="$CCP_HOME/config.json"
  [[ -f "$cfg" ]] || { echo "ccp not initialized. Run: ccp init" >&2; return 1; }
  python3 -c "
import json
providers = json.load(open('$cfg'))
for p in providers:
    for m in p.get('models', []):
        print(f\"  {m}  ({p['name']})\")
"
}

# ── cc-proxy-stop: 데몬 종료 ─────────────────────────────────────────────
cc-proxy-stop() {
  pkill -f "claude-code-proxy$" && echo "claude-code-proxy stopped" || echo "not running"
}

# ── Legacy aliases ────────────────────────────────────────────────────────
claude-gemini()  { CC_MODEL="gemini-3.1-pro-preview" claude-code-proxy "$@"; }
claude-glm()     { CC_MODEL="glm-5"                  claude-code-proxy "$@"; }
claude-alibaba() {
  local model="${1:-kimi-k2.5}"; shift 2>/dev/null || true
  CC_MODEL="$model" claude-code-proxy "$@"
}
