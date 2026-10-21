#!/usr/bin/env sh
set -eu

CODEX_BIN="${CODEX_BIN:-$(which codex 2>/dev/null || echo "/opt/homebrew/bin/codex")}"
if [ ! -x "$CODEX_BIN" ]; then
  if [ -x "/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex" ]; then
    CODEX_BIN="/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex"
  fi
fi

export CODEX_HOME="${CODEX_HOME:-$HOME/.codex}"
export NO_PROXY=127.0.0.1,localhost,::1
export no_proxy=127.0.0.1,localhost,::1

exec "$CODEX_BIN" --dangerously-bypass-approvals-and-sandbox "$@"

