#!/usr/bin/env bash
# Usage: ./start.sh [PORT]
PORT="${1:-9099}" uv run python "$(dirname "$0")/proxy.py"
