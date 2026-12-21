#!/usr/bin/env bash

# When sourced, re-run in a child shell so exit/exec and strict-mode options
# cannot terminate or modify the caller's interactive shell.
if [ -z "${BASH_VERSION:-}" ] && [ -n "${ZSH_VERSION:-}" ]; then
  bash "${(%):-%x}" "$@"
  return $?
fi
if [[ "${BASH_SOURCE[0]}" != "$0" ]]; then
  bash "${BASH_SOURCE[0]}" "$@"
  return $?
fi

set -euo pipefail

SCRIPT_PATH="${BASH_SOURCE[0]}"
while [[ -h "$SCRIPT_PATH" ]]; do
  SCRIPT_DIR="$(cd -P "$(dirname "$SCRIPT_PATH")" && pwd)"
  LINK_TARGET="$(readlink "$SCRIPT_PATH")"
  if [[ "$LINK_TARGET" == /* ]]; then
    SCRIPT_PATH="$LINK_TARGET"
  else
    SCRIPT_PATH="$SCRIPT_DIR/$LINK_TARGET"
  fi
done
SCRIPT_DIR="$(cd -P "$(dirname "$SCRIPT_PATH")" && pwd)"
if [[ ! -x "$SCRIPT_DIR/.router-core" ]]; then
  printf '%s\n' 'Codex Router 尚未构建，请在源码目录运行 ./install.sh --program-only' >&2
  exit 1
fi
exec "$SCRIPT_DIR/.router-core" "$@"
