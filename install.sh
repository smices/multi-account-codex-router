#!/usr/bin/env bash

set -euo pipefail

PROJECT_DIR="$(cd -P "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
VENV_DIR="$PROJECT_DIR/.venv"
HOME_LAUNCHER="$HOME/codex.sh"
PROJECT_LAUNCHER="$PROJECT_DIR/codex.sh"
SHARED_HOME="$HOME/.codex-router/shared"
FORCE=0
PROGRAM_ONLY=0

die() {
  printf 'Error: %s\n' "$*" >&2
  exit 1
}

usage() {
  cat <<'EOF'
Usage: ./install.sh [--force|-f|--program-only|--help|-h]

  --force, -f  Install missing required tools and replace the launcher after backup. Preserve existing presets.
  --program-only  Update runtime only. Leave personal files and launcher intact.
  --help, -h   Show this help.
EOF
}

if (( $# > 1 )); then usage >&2; die "Only one install option is supported."; fi
case "${1:-}" in
  "") ;;
  --program-only) PROGRAM_ONLY=1 ;;
  --force|-f) FORCE=1 ;;
  --help|-h) usage; exit 0 ;;
  *) usage >&2; die "Unknown option: $1" ;;
esac

confirm_install() {
  local prompt="$1" reply
  if (( FORCE == 1 )); then
    return 0
  fi
  if [[ ! -t 0 ]]; then
    return 1
  fi
  read -r -p "$prompt [Y/n] " reply
  [[ -z "$reply" || "$reply" =~ ^[Yy]([Ee][Ss])?$ ]]
}

confirm_overwrite() {
  local prompt="$1" reply
  if (( FORCE == 1 )); then
    return 0
  fi
  if [[ ! -t 0 ]]; then
    return 1
  fi
  read -r -p "$prompt [y/N] " reply
  [[ "$reply" =~ ^[Yy]([Ee][Ss])?$ ]]
}

require_curl() {
  command -v curl >/dev/null 2>&1 || die "curl is required for automatic installation."
}

ensure_codex() {
  if command -v codex >/dev/null 2>&1; then
    return
  fi
  if ! confirm_install "Codex CLI is missing. Install it with the official OpenAI installer"; then
    die "Codex CLI is required. Install it or rerun ./install.sh --force."
  fi
  require_curl
  curl -fsSL https://chatgpt.com/codex/install.sh | sh
  export PATH="$HOME/.local/bin:$PATH"
  hash -r
  command -v codex >/dev/null 2>&1 || die "Codex CLI installation completed but codex is not on PATH."
}

rtk_is_token_killer() {
  command -v rtk >/dev/null 2>&1 && rtk --version >/dev/null 2>&1 && rtk gain --help >/dev/null 2>&1
}

ensure_rtk() {
  if rtk_is_token_killer; then
    return
  fi
  if command -v rtk >/dev/null 2>&1; then
    die "An incompatible rtk command is installed. Remove it before installing rtk-ai/rtk."
  fi
  if ! confirm_install "RTK Token Killer is missing. Install it from rtk-ai/rtk"; then
    die "RTK Token Killer is required. Install it or rerun ./install.sh --force."
  fi
  require_curl
  curl -fsSL https://raw.githubusercontent.com/rtk-ai/rtk/refs/heads/master/install.sh | sh
  export PATH="$HOME/.local/bin:$PATH"
  hash -r
  rtk_is_token_killer || die "RTK installation failed verification; expected the gain subcommand to be available."
}

for required in \
  "$PROJECT_LAUNCHER" \
  "$PROJECT_DIR/router_diagnostics.py" \
  "$PROJECT_DIR/router_local.py" \
  "$PROJECT_DIR/router_vault.py" \
  "$PROJECT_DIR/router_flow.py" \
  "$PROJECT_DIR/router_fleet.py" \
  "$PROJECT_DIR/router_cluster.py" \
  "$PROJECT_DIR/router_node.py" \
  "$PROJECT_DIR/router_wizard.py" \
  "$PROJECT_DIR/router_tui.py" \
  "$PROJECT_DIR/router_ops.py" \
  "$PROJECT_DIR/_codex.py" \
  "$PROJECT_DIR/pyproject.toml" \
  "$PROJECT_DIR/uv.lock" \
  "$PROJECT_DIR/presets/sol-luna/AGENTS.md" \
  "$PROJECT_DIR/presets/sol-luna/RTK.md" \
  "$PROJECT_DIR/presets/sol-luna/config.toml" \
  "$PROJECT_DIR/presets/sol-luna/efficient.config.toml" \
  "$PROJECT_DIR/presets/sol-luna/quality.config.toml" \
  "$PROJECT_DIR/presets/sol-luna/agents/luna-worker.toml" \
  "$PROJECT_DIR/presets/sol-luna/agents/sol-general.toml"; do
  [[ -f "$required" ]] || die "Incomplete checkout; missing repository preset component: ${required#$PROJECT_DIR/}"
done

command -v uv >/dev/null 2>&1 || die "uv is required. Install it using the official instructions: https://docs.astral.sh/uv/getting-started/installation/"

ensure_codex
ensure_rtk

UV_PROJECT_ENVIRONMENT="$VENV_DIR" uv sync --locked --project "$PROJECT_DIR"
"$VENV_DIR/bin/python" -c 'import tomllib' || die "The uv environment does not provide Python 3.11+ with tomllib."

if [[ -f "$PROJECT_DIR/go.mod" ]] && command -v go >/dev/null; then
  (cd "$PROJECT_DIR" && GOTOOLCHAIN=local go build -trimpath -o .router-core ./cmd/router-core)
fi
if (( PROGRAM_ONLY )); then exit 0; fi

PRESET_EXISTS=0
for target in AGENTS.md RTK.md config.toml \
  efficient.config.toml quality.config.toml \
  agents/luna-worker.toml agents/sol-general.toml; do
  if [[ -e "$SHARED_HOME/$target" || -L "$SHARED_HOME/$target" ]]; then
    PRESET_EXISTS=1
    break
  fi
done

PRESET_APPLIED=0
if (( PRESET_EXISTS == 0 )); then
  "$VENV_DIR/bin/python" "$PROJECT_DIR/_codex.py" config apply
  PRESET_APPLIED=1
else
  printf 'Preserved local configuration. Use codex.sh config preview to compare.\n'
fi

if [[ -e "$HOME_LAUNCHER" || -L "$HOME_LAUNCHER" ]]; then
  if [[ -L "$HOME_LAUNCHER" && "$(readlink "$HOME_LAUNCHER")" == "$PROJECT_LAUNCHER" ]]; then
    :
  elif ! confirm_overwrite "Existing launcher found. Replace it"; then
    printf 'Skipped existing launcher. Use ./install.sh --force to replace it.\n'
  else
    BACKUP_PATH="$HOME_LAUNCHER.pre-router-backup.$(date +%Y%m%d%H%M%S)"
    mv "$HOME_LAUNCHER" "$BACKUP_PATH"
    printf 'Existing launcher backed up to: %s\n' "$BACKUP_PATH"
  fi
fi

if [[ ! -e "$HOME_LAUNCHER" && ! -L "$HOME_LAUNCHER" ]]; then
  ln -s "$PROJECT_LAUNCHER" "$HOME_LAUNCHER"
fi

if [[ -L "$HOME_LAUNCHER" && "$(readlink "$HOME_LAUNCHER")" == "$PROJECT_LAUNCHER" ]]; then
  printf 'Installed launcher: %s -> %s\n' "$HOME_LAUNCHER" "$PROJECT_LAUNCHER"
fi
printf 'Python environment: %s\n' "$VENV_DIR"
if (( PRESET_APPLIED == 1 )); then
  printf 'Applied the portable Codex/Astra/Sol/Luna preset.\n'
fi
printf 'Authentication and session files were not modified.\n'
printf 'Next: ~/codex.sh account list\n'
