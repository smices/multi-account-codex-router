#!/usr/bin/env bash

set -euo pipefail

PROJECT_DIR="$(cd -P "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CORE_BINARY="$PROJECT_DIR/.router-core"
BUILD_TMP=""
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

  --force, -f     Install missing required tools and replace the launcher after backup. Preserve existing presets.
  --program-only  Build and atomically update the Go runtime. Leave personal files and launcher intact.
  --help, -h      Show this help.

The runtime is built from this checkout with Go 1.24+ and CGO disabled.
EOF
}

cleanup_build() {
  if [[ -n "$BUILD_TMP" ]]; then
    rm -f "$BUILD_TMP"
  fi
}
trap cleanup_build EXIT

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
  "$PROJECT_DIR/go.mod" \
  "$PROJECT_DIR/cmd/router-core/main.go" \
  "$PROJECT_DIR/cmd/router-core/dispatch.go" \
  "$PROJECT_DIR/cmd/router-core/common.go" \
  "$PROJECT_DIR/presets/sol-luna/AGENTS.md" \
  "$PROJECT_DIR/presets/sol-luna/RTK.md" \
  "$PROJECT_DIR/presets/sol-luna/config.toml" \
  "$PROJECT_DIR/presets/sol-luna/efficient.config.toml" \
  "$PROJECT_DIR/presets/sol-luna/quality.config.toml" \
  "$PROJECT_DIR/presets/sol-luna/agents/luna-worker.toml" \
  "$PROJECT_DIR/presets/sol-luna/agents/sol-general.toml"; do
  [[ -f "$required" ]] || die "Incomplete checkout; missing repository preset component: ${required#$PROJECT_DIR/}"
done

command -v go >/dev/null 2>&1 || die "Go 1.24 or newer is required to build the Router runtime."

ensure_codex
ensure_rtk

[[ ! -d "$CORE_BINARY" || -L "$CORE_BINARY" ]] || die "Cannot replace .router-core because it is a directory."
BUILD_TMP="$(mktemp "$PROJECT_DIR/.router-core.tmp.XXXXXX")" || die "Cannot create a temporary Go runtime file."
if ! (cd "$PROJECT_DIR" && CGO_ENABLED=0 GOTOOLCHAIN=local go build -trimpath -buildvcs=false -ldflags="-s -w" -o "$BUILD_TMP" ./cmd/router-core); then
  die "Go runtime build failed; the current runtime and launcher were preserved."
fi
chmod 0755 "$BUILD_TMP" || die "Cannot set the Go runtime executable mode."
[[ -x "$BUILD_TMP" ]] || die "Go build did not create an executable runtime."
mv -f "$BUILD_TMP" "$CORE_BINARY" || die "Cannot atomically replace the Go runtime."
BUILD_TMP=""
printf 'Built Go runtime: %s\n' "${CORE_BINARY#$PROJECT_DIR/}"

if [[ -f "$HOME/.codex-router/private/worker" ]]; then
  "$CORE_BINARY" local refresh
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
  "$CORE_BINARY" config apply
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
if (( PRESET_APPLIED == 1 )); then
  printf 'Applied the portable Codex/Astra/Sol/Luna preset.\n'
fi
printf 'Authentication and session files were not modified.\n'
printf 'Next: ~/codex.sh account list\n'
